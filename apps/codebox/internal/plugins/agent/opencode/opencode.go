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
		prepScript = string(browserGuestPrep)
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
		browserFingerprint = browserMCPFingerprint(prepScript, ids, pkgs, bins)
		bootEnv[BrowserMCPIDsEnv] = strings.Join(ids, ",")
		bootEnv[BrowserMCPPackagesEnv] = strings.Join(pkgs, " ")
		bootEnv[BrowserMCPBinariesEnv] = strings.Join(bins, " ")
		bootEnv[BrowserMCPFingerprintEnv] = browserFingerprint
		bootEnv[BrowserMCPNoUpdateChecksEnv] = "1"
		readinessProbe = fmt.Sprintf(
			`[ -f %s ] && [ "$(opencode --version 2>/dev/null)" = "opencode v%s" ] && [ "$(cat %s 2>/dev/null)" = "${%s:-}" ]`,
			guestToolchainMarker, Version, guestBrowserMCPMarker, BrowserMCPFingerprintEnv,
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

func browserMCPFingerprint(prepScript string, ids, pkgs, bins []string) string {
	parts := []string{
		Version,
		prepScript,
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
