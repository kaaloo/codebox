// Package opencode implements the OpenCode v2 Coding Agent plugin
// (plugin.AgentPlugin), including its embedded guest preparation scripts,
// managed configuration composer, symlink-confined trust input scanner,
// interactive TUI launcher, and ACP command descriptor.
//
// It depends exclusively on internal/plugin, agentutil, and the Go standard
// library — never on internal/core, internal/codebox, or any runtime/provider
// plugin.
package opencode

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/agent/internal/agentutil"
)

//go:embed assets/opencode-config.json assets/guest-prep.sh assets/browser-guest-prep.sh assets/browser-guest-nss-trust.sh assets/opencode-status-tui.tsx
var embeddedAssets embed.FS

const (
	// PluginID is the stable machine identifier for OpenCode.
	PluginID = "opencode"
	// NPMPackage is the managed npm package providing the `opencode` CLI.
	NPMPackage = "@opencode/cli"
	// Version is the pinned OpenCode v2 CLI release.
	Version = "2.4.1"
	// DefaultPort is the TCP port used by `opencode serve` in backend isolation.
	DefaultPort = 4096

	// Managed environment variable names injected into the guest.
	ConfigContentEnv            = "OPENCODE_CONFIG_CONTENT"
	DisableUpdateEnv            = "OPENCODE_DISABLE_AUTOUPDATE"
	VersionEnv                  = "CODEBOX_OPENCODE_VERSION"
	BrowserMCPIDsEnv            = "CODEBOX_BROWSER_MCP_IDS"
	BrowserMCPPackagesEnv       = "CODEBOX_BROWSER_MCP_PACKAGES"
	BrowserMCPBinariesEnv       = "CODEBOX_BROWSER_MCP_BINARIES"
	BrowserMCPFingerprintEnv    = "CODEBOX_BROWSER_MCP_FINGERPRINT"
	BrowserMCPNoUpdateChecksEnv = "CHROME_DEVTOOLS_MCP_NO_UPDATE_CHECKS"
	GuestLogPath                = "/var/log/opencode.log"
	GuestSkillsDir              = "$XDG_CONFIG_HOME/opencode/skills"
	GuestStatusBarTarget        = "$XDG_CONFIG_HOME/opencode/plugins/codebox-status"
	guestToolchainMarker        = "/var/lib/codebox/toolchain-ready"
	guestBrowserMCPMarker       = "/var/lib/codebox/browser-mcps-ready"
)

var (
	_ plugin.AgentPlugin     = (*Plugin)(nil)
	_ plugin.LogPathProvider = (*Plugin)(nil)

	baseConfigJSON       = mustAsset("assets/opencode-config.json")
	guestPrepScript      = mustAsset("assets/guest-prep.sh")
	browserGuestPrep     = mustAsset("assets/browser-guest-prep.sh")
	browserNSSTrust      = mustAsset("assets/browser-guest-nss-trust.sh")
	opencodeStatusTUITSX = mustAsset("assets/opencode-status-tui.tsx")
)

func mustAsset(name string) []byte {
	data, err := embeddedAssets.ReadFile(name)
	if err != nil {
		panic(fmt.Sprintf("plugin opencode : ressource embarquée %s manquante : %v", name, err))
	}
	return data
}

// BrowserNSSTrustScript returns the embedded helper importing sandbox CAs into
// Chromium's NSS database for browser-capable runtimes.
func BrowserNSSTrustScript() string {
	return string(browserNSSTrust)
}

// Plugin registers OpenCode v2 as a coding agent plugin.
type Plugin struct{}

// New returns a new OpenCode AgentPlugin.
func New() *Plugin { return &Plugin{} }

// GuestLogPath returns OpenCode's guest log path for read-only `codebox logs`.
func (p *Plugin) GuestLogPath() string { return GuestLogPath }

func (p *Plugin) Meta() plugin.PluginMeta {
	return plugin.PluginMeta{
		ID:          PluginID,
		DisplayName: "OpenCode",
		Description: "Agent de code OpenCode v2 (modes full et backend, ACP, MCP distants et navigateur).",
	}
}

func (p *Plugin) Capabilities() plugin.AgentCapabilities {
	return plugin.AgentCapabilities{
		SupportedProtocols:         []plugin.WireProtocol{plugin.ProtocolOpenAICompletions},
		RequiresFullIsolation:      false,
		RequiresReliableToolStream: false,
		SupportsACP:                true,
		SupportsRemoteMCP:          true,
		SupportsBrowserMCP:         true,
		SupportsStatusBar:          true,
	}
}

func (p *Plugin) ConfigFields() []plugin.FieldSpec { return nil }

// ValidateSelection checks agent configuration, isolation mode, endpoint
// protocols, model reference, and MCP descriptors before init or launch.
func (p *Plugin) ValidateSelection(input plugin.AgentRenderInput) error {
	var empty struct{}
	if err := agentutil.DecodeStrictJSON(input.AgentConfig, &empty); err != nil {
		return fmt.Errorf("configuration de l'agent OpenCode invalide : %w", err)
	}
	iso := input.Isolation
	if iso == "" {
		iso = plugin.IsolationFull
	}
	if !iso.Valid() {
		return fmt.Errorf("niveau d'isolation invalide %q pour OpenCode", iso)
	}
	if input.BackendPort < 0 || input.BackendPort > 65535 {
		return fmt.Errorf("port serveur backend OpenCode invalide %d (attendu entre 1 et 65535)", input.BackendPort)
	}

	caps := p.Capabilities()
	seenInstances := make(map[string]bool, len(input.Endpoints))
	for _, ep := range input.Endpoints {
		if err := plugin.ValidatePluginID(ep.InstanceID); err != nil {
			return fmt.Errorf("identifiant d'instance de fournisseur invalide : %w", err)
		}
		if seenInstances[ep.InstanceID] {
			return fmt.Errorf("le fournisseur %q est configuré plusieurs fois", ep.InstanceID)
		}
		seenInstances[ep.InstanceID] = true
		if !caps.SupportsProtocol(ep.Protocol) {
			return fmt.Errorf("OpenCode ne prend pas en charge le protocole %q du fournisseur %q", ep.Protocol, ep.InstanceID)
		}
		if agentutil.EffectiveGuestBaseURL(ep) == "" {
			return fmt.Errorf("le fournisseur %q n'indique aucune URL de base exploitable", ep.InstanceID)
		}
		if ep.RequiresKey && strings.TrimSpace(ep.GuestAPIKeyEnv) == "" {
			return fmt.Errorf("le fournisseur %q n'indique pas de variable d'environnement invitée pour sa clé API", ep.InstanceID)
		}
	}

	if sel := strings.TrimSpace(input.SelectedModel); sel != "" {
		inst, modelID, ok := strings.Cut(sel, "/")
		if !ok || inst == "" || modelID == "" {
			return fmt.Errorf("référence de modèle invalide %q : format attendu <fournisseur>/<modèle>", sel)
		}
		if len(input.Endpoints) > 0 && !seenInstances[inst] {
			configured := make([]string, 0, len(seenInstances))
			for id := range seenInstances {
				configured = append(configured, id)
			}
			sort.Strings(configured)
			return fmt.Errorf("le modèle %q référence un fournisseur non configuré %q (fournisseurs configurés : %s)", sel, inst, strings.Join(configured, ", "))
		}
	}

	for _, c := range input.MCPConnectors {
		if strings.TrimSpace(c.Name) == "" || strings.TrimSpace(c.Endpoint) == "" {
			return errors.New("un connecteur MCP distant OpenCode exige un nom et une URL")
		}
	}
	for _, b := range input.BrowserMCPs {
		if strings.TrimSpace(b.ID) == "" || strings.TrimSpace(b.Name) == "" || strings.TrimSpace(b.Package) == "" || strings.TrimSpace(b.Version) == "" || strings.TrimSpace(b.Command) == "" {
			return errors.New("un connecteur MCP navigateur OpenCode exige un identifiant, un nom, un paquet, une version et une commande")
		}
	}
	return nil
}

// DefaultModel chooses the preferred "<instanceID>/<modelID>" across endpoints.
func (p *Plugin) DefaultModel(endpoints []plugin.InferenceEndpoint) string {
	return agentutil.DefaultModelFromEndpoints(endpoints, nil)
}

// BuildGuestSpec renders the runtime-agnostic OpenCode guest boot specification
// from the resolved InferenceEndpoint IR without embedding any secret values.
func (p *Plugin) BuildGuestSpec(input plugin.AgentRenderInput) (plugin.AgentGuestSpec, error) {
	if err := p.ValidateSelection(input); err != nil {
		return plugin.AgentGuestSpec{}, err
	}
	configContent, err := ComposeConfigContent(input)
	if err != nil {
		return plugin.AgentGuestSpec{}, err
	}

	bootEnv := map[string]string{
		ConfigContentEnv: configContent,
		DisableUpdateEnv: "1",
		VersionEnv:       Version,
	}

	needsBrowser := len(input.BrowserMCPs) > 0
	prepScript := string(guestPrepScript)
	browserFingerprint := ""
	readinessProbe := fmt.Sprintf(
		`[ -f %s ] && [ "$(opencode --version 2>/dev/null)" = "opencode v%s" ]`,
		guestToolchainMarker, Version,
	)

	if needsBrowser {
		prepScript = string(browserGuestPrep) + githubCLIInstallScript() + browserDevToolsStartScript()
		sortedBrowsers := append([]plugin.BrowserMCP(nil), input.BrowserMCPs...)
		sort.Slice(sortedBrowsers, func(i, j int) bool { return sortedBrowsers[i].ID < sortedBrowsers[j].ID })

		ids := make([]string, 0, len(sortedBrowsers))
		pkgs := make([]string, 0, len(sortedBrowsers))
		bins := make([]string, 0, len(sortedBrowsers))
		for _, b := range sortedBrowsers {
			ids = append(ids, b.ID)
			pkgs = append(pkgs, b.Package+"@"+b.Version)
			bins = append(bins, b.Command)
		}
		profileRev := browserGuestProfileRevision(prepScript, ids, pkgs, bins)
		browserFingerprint = browserMCPFingerprint(profileRev, ids, pkgs, bins)
		bootEnv["CODEBOX_APT_SNAPSHOT"] = browserAptSnapshot
		bootEnv["CODEBOX_CHROMIUM_PACKAGE_VERSION_AMD64"] = browserChromiumPackageVersionAMD64
		bootEnv["CODEBOX_CHROMIUM_PACKAGE_VERSION_ARM64"] = browserChromiumPackageVersionARM64
		bootEnv["CODEBOX_CHROMIUM_VERSION_AMD64"] = browserChromiumVersionAMD64
		bootEnv["CODEBOX_CHROMIUM_VERSION_ARM64"] = browserChromiumVersionARM64
		bootEnv["CODEBOX_FONTS_LIBERATION_VERSION"] = browserFontsLiberationVersion
		bootEnv["CODEBOX_NODE_VERSION"] = browserNodeVersion
		bootEnv["CODEBOX_NODE_NPM_VERSION"] = browserNodeNPMVersion
		bootEnv["CODEBOX_NODE_SHA256_AMD64"] = browserNodeSHA256AMD64
		bootEnv["CODEBOX_NODE_SHA256_ARM64"] = browserNodeSHA256ARM64
		bootEnv["CODEBOX_BROWSER_PROFILE"] = profileRev
		bootEnv[BrowserMCPIDsEnv] = strings.Join(ids, ",")
		bootEnv[BrowserMCPPackagesEnv] = strings.Join(pkgs, " ")
		bootEnv[BrowserMCPBinariesEnv] = strings.Join(bins, " ")
		bootEnv[BrowserMCPFingerprintEnv] = browserFingerprint
		bootEnv[BrowserMCPNoUpdateChecksEnv] = "1"
		readinessProbe = fmt.Sprintf(
			`[ -f %s ] && [ "$(opencode --version 2>/dev/null)" = "opencode v%s" ] && [ "$(cat %s 2>/dev/null)" = "${%s:-}" ] && { case ",${%s:-}," in *,chrome-devtools,*) curl -fsS http://127.0.0.1:9222/json/version >/dev/null 2>&1 ;; *) true ;; esac; }`,
			guestToolchainMarker, Version, guestBrowserMCPMarker, BrowserMCPFingerprintEnv, BrowserMCPIDsEnv,
		)
	}

	backendPort := DefaultPort
	if input.BackendPort > 0 {
		backendPort = input.BackendPort
	}
	digest := computeConfigDigest(Version, configContent, prepScript, browserFingerprint)
	return plugin.AgentGuestSpec{
		BootEnv:        bootEnv,
		PrepScript:     prepScript,
		ReadinessProbe: readinessProbe,
		ServerEntrypoint: []string{
			"opencode", "serve",
			"--hostname", "0.0.0.0",
			"--port", strconv.Itoa(backendPort),
		},
		GuestLogPath:    GuestLogPath,
		NeedsBrowser:    needsBrowser,
		ConfigDigest:    digest,
		SkillsDir:       GuestSkillsDir,
		StatusBarTarget: GuestStatusBarTarget,
		StatusBarFiles: map[string][]byte{
			"tui.tsx": append([]byte(nil), opencodeStatusTUITSX...),
		},
	}, nil
}

// LaunchInteractive probes whether the guest holds an existing OpenCode
// session and whether the installed CLI advertises --continue, then attaches
// the foreground OpenCode TUI through sess.
func (p *Plugin) LaunchInteractive(ctx context.Context, sess plugin.GuestSession, input plugin.AgentRenderInput) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if sess == nil {
		return errors.New("session invitée requise pour lancer OpenCode")
	}
	if err := p.ValidateSelection(input); err != nil {
		return err
	}
	ws := strings.TrimSpace(sess.WorkspacePath())
	if ws == "" {
		ws = "/workspace"
	}

	listRes, listErr := sess.ExecShell(ctx, fmt.Sprintf("cd %s && opencode session list --standalone --format json", agentutil.ShellQuote(ws)))
	if listErr == nil && listRes.ExitCode != 0 {
		listErr = fmt.Errorf("la liste des sessions OpenCode s'est terminée avec le code %d", listRes.ExitCode)
	}
	hasSessions := false
	if listErr == nil {
		hasSessions, listErr = HasSessions(listRes.Stdout)
	}

	var helpOut string
	var helpErr error
	if listErr == nil && hasSessions {
		helpRes, err := sess.Exec(ctx, "opencode", "--help")
		helpErr = err
		if helpErr == nil && helpRes.ExitCode != 0 {
			helpErr = fmt.Errorf("l'aide OpenCode s'est terminée avec le code %d", helpRes.ExitCode)
		}
		helpOut = helpRes.Stdout + "\n" + helpRes.Stderr
	}

	resumeArgs, _ := ResumeArgs(hasSessions, listErr, helpOut, helpErr)
	args := append([]string{"--standalone"}, resumeArgs...)
	return sess.ExecInteractive(ctx, ws, map[string]string{DisableUpdateEnv: "1"}, "opencode", args...)
}

// ACPCommand returns the non-TTY command and arguments used by Core's ACP
// broker inside a full-isolation guest.
func (p *Plugin) ACPCommand(input plugin.AgentRenderInput) (string, []string, error) {
	iso := input.Isolation
	if iso == "" {
		iso = plugin.IsolationFull
	}
	if iso != plugin.IsolationFull {
		return "", nil, errors.New("ACP avec OpenCode nécessite l'isolation full")
	}
	return "opencode", []string{"acp"}, nil
}

const (
	browserAptSnapshot                 = "20261002T000000Z"
	browserChromiumPackageVersionAMD64 = "154.0.8037.92-1~deb12u1"
	browserChromiumPackageVersionARM64 = "154.0.8037.57-1~deb12u1"
	browserChromiumVersionAMD64        = "154.0.8037.92"
	browserChromiumVersionARM64        = "154.0.8037.57"
	browserFontsLiberationVersion      = "1:1.07.4-11"
	browserNodeVersion                 = "22.14.0"
	browserNodeNPMVersion              = "10.9.2"
	browserNodeSHA256AMD64             = "69b09dba5c8dcb05c4e4273a4340db1005abeafe3927efda2bc5b249e80437ec"
	browserNodeSHA256ARM64             = "08bfbf538bad0e8cbb0269f0173cca28d705874a67a22f60b57d99dc99e30050"

	githubCLIVersion  = "2.100.0"
	githubCLIAMD64SHA = "e4d4bb4498e8d007abe545b6568926793ace1b6447da598294a610018cb164be"
	githubCLIARM64SHA = "ea4e7a581a32ccad6cc7923cb1576ac5859ba4b9a16ab22eb8f8a96e78e2e961"
)

func githubCLIInstallScript() string {
	return fmt.Sprintf(`
codebox_install_gh() (
  set -eu
version=%s
case "$(uname -m)" in
  x86_64|amd64) arch=amd64; digest=%s ;;
  aarch64|arm64) arch=arm64; digest=%s ;;
  *) echo "GitHub CLI %s indisponible pour l'architecture de la sandbox $(uname -m)" >&2; exit 1 ;;
esac
binary=/usr/local/bin/gh
if [ -x "$binary" ] && "$binary" --version 2>/dev/null | grep -q "^gh version $version"; then
  exit 0
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT HUP INT TERM
archive="$tmp/gh.tar.gz"
asset="gh_${version}_linux_${arch}.tar.gz"
curl -fsSL "https://github.com/cli/cli/releases/download/v${version}/${asset}" -o "$archive"
printf '%%s  %%s\n' "$digest" "$archive" | sha256sum -c - >/dev/null
tar -xzf "$archive" -C "$tmp"
mkdir -p /usr/local/bin
cp "$tmp/gh_${version}_linux_${arch}/bin/gh" "$tmp/gh"
chmod 0755 "$tmp/gh"
mv "$tmp/gh" "$binary"
"$binary" --version | grep -q "^gh version $version"
)
codebox_install_gh
`, githubCLIVersion, githubCLIAMD64SHA, githubCLIARM64SHA, githubCLIVersion)
}

func browserDevToolsStartScript() string {
	// The start script is persisted at creation, so inspect the current guest
	// env at every boot rather than baking in the initial connector selection.
	// Import the sandbox interception CA (and optional host CA bundle) into
	// Chromium's NSS database before launching headless Chromium on guest
	// loopback port 9222, then wait up to 30 seconds until DevTools answers.
	return "case \",${" + BrowserMCPIDsEnv + ":-},\" in\n" +
		"  *,chrome-devtools,*)\n" +
		"    mkdir -p /var/log/codebox\n" +
		string(browserNSSTrust) +
		"    codebox_import_browser_cas /.msb/tls/ca.pem /.msb/tls/host-cas.pem \"${HOME:-/root}/.pki/nssdb\"\n" +
		"    if ! curl -fsS http://127.0.0.1:9222/json/version >/dev/null 2>&1; then\n" +
		"      chromium --headless --no-sandbox --disable-gpu --disable-dev-shm-usage --no-first-run --no-default-browser-check --remote-debugging-address=127.0.0.1 --remote-debugging-port=9222 --user-data-dir=/var/lib/codebox/chromium-profile >/var/log/codebox/chromium.log 2>&1 &\n" +
		"    fi\n" +
		"    attempt=0\n" +
		"    until curl -fsS http://127.0.0.1:9222/json/version >/dev/null 2>&1; do\n" +
		"      attempt=$((attempt + 1))\n" +
		"      if [ \"$attempt\" -ge 30 ]; then echo \"l'endpoint DevTools de Chromium dans la sandbox n'est pas devenu disponible\" >&2; exit 1; fi\n" +
		"      sleep 1\n" +
		"    done\n" +
		"    ;;\n" +
		"esac\n"
}

func browserGuestProfileRevision(prepScript string, ids, pkgs, bins []string) string {
	parts := []string{
		prepScript,
		browserAptSnapshot,
		browserChromiumPackageVersionAMD64,
		browserChromiumPackageVersionARM64,
		browserFontsLiberationVersion,
		browserNodeVersion,
		browserNodeNPMVersion,
		browserNodeSHA256AMD64,
		browserNodeSHA256ARM64,
		Version,
		strings.Join(ids, ","),
		strings.Join(pkgs, "\x00"),
		strings.Join(bins, "\x00"),
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func browserMCPFingerprint(profileRevision string, ids, pkgs, bins []string) string {
	parts := []string{
		profileRevision,
		strings.Join(ids, ","),
		strings.Join(pkgs, "\x00"),
		strings.Join(bins, "\x00"),
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func computeConfigDigest(version, configContent, prepScript, browserFingerprint string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		PluginID,
		version,
		configContent,
		prepScript,
		browserFingerprint,
	}, "\x00")))
	return hex.EncodeToString(sum[:])
}
