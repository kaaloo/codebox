// Package pi implements the Pi coding agent plugin (plugin.AgentPlugin) for
// @earendil-works/pi-coding-agent, including its embedded guest preparation
// script, status bar extension, IR-driven configuration composer,
// symlink-confined trust scanner, and interactive TUI launcher.
//
// It depends exclusively on internal/plugin, agentutil, and the Go standard
// library — never on internal/core, internal/codebox, or any runtime/provider
// plugin.
package pi

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/agent/internal/agentutil"
)

//go:embed assets/pi-guest-prep.sh assets/pi-status-extension.ts
var embeddedAssets embed.FS

const (
	// PluginID is the stable machine identifier for Pi.
	PluginID = "pi"
	// Package is the pinned npm package providing the `pi` CLI.
	Package = "@earendil-works/pi-coding-agent"
	// Version is the pinned Pi CLI release.
	Version = "1.6.0"

	// Managed guest environment variables consumed by pi-guest-prep.sh.
	VersionEnv           = "CODEBOX_PI_VERSION"
	ModelsEnv            = "CODEBOX_PI_MODELS_JSON"
	SettingsEnv          = "CODEBOX_PI_SETTINGS_JSON"
	MCPEnv               = "CODEBOX_PI_MCP_JSON"
	ConfigFingerprintEnv = "CODEBOX_PI_CONFIG_FINGERPRINT"
	SkipVersionCheckEnv  = "PI_SKIP_VERSION_CHECK"

	GuestLogPath         = "/var/log/pi.log"
	GuestSkillsDir       = "$HOME/.pi/agent/skills"
	GuestStatusBarTarget = "$HOME/.pi/agent/extensions/codebox-status"

	guestToolchainMarker = "/var/lib/codebox/toolchain-ready"
	guestPiConfigMarker  = "/var/lib/codebox/pi-config-ready"
	guestSessionProbe    = `find "$HOME/.pi/agent/sessions" -name '*.jsonl' 2>/dev/null | head -n 1`
)

var (
	_ plugin.AgentPlugin     = (*Plugin)(nil)
	_ plugin.LogPathProvider = (*Plugin)(nil)

	piGuestPrepScript   = mustAsset("assets/pi-guest-prep.sh")
	piStatusExtensionTS = mustAsset("assets/pi-status-extension.ts")
)

func mustAsset(name string) []byte {
	data, err := embeddedAssets.ReadFile(name)
	if err != nil {
		panic(fmt.Sprintf("plugin pi : ressource embarquée %s manquante : %v", name, err))
	}
	return data
}

// Plugin registers Pi as a coding agent plugin.
type Plugin struct{}

// New returns a new Pi AgentPlugin.
func New() *Plugin { return &Plugin{} }

// GuestLogPath returns Pi's guest log path for read-only `codebox logs`.
func (p *Plugin) GuestLogPath() string { return GuestLogPath }

func (p *Plugin) Meta() plugin.PluginMeta {
	return plugin.PluginMeta{
		ID:          PluginID,
		DisplayName: "Pi",
		Description: "Agent de code Pi en mode TUI autonome (isolation full uniquement, MCP distants).",
	}
}

func (p *Plugin) Capabilities() plugin.AgentCapabilities {
	return plugin.AgentCapabilities{
		SupportedProtocols:         []plugin.WireProtocol{plugin.ProtocolOpenAICompletions},
		RequiresFullIsolation:      true,
		RequiresReliableToolStream: true,
		SupportsACP:                false,
		SupportsRemoteMCP:          true,
		SupportsBrowserMCP:         false,
		SupportsStatusBar:          true,
	}
}

func (p *Plugin) ConfigFields() []plugin.FieldSpec { return nil }

// ValidateSelection checks full-isolation requirement, unsupported browser MCPs,
// wire protocol support, and data-driven streaming tool-call reliability.
func (p *Plugin) ValidateSelection(input plugin.AgentRenderInput) error {
	var empty struct{}
	if err := agentutil.DecodeStrictJSON(input.AgentConfig, &empty); err != nil {
		return fmt.Errorf("configuration de l'agent Pi invalide : %w", err)
	}
	iso := input.Isolation
	if iso == "" {
		iso = plugin.IsolationFull
	}
	if !iso.Valid() {
		return fmt.Errorf("niveau d'isolation invalide %q pour Pi", iso)
	}
	if iso != plugin.IsolationFull {
		return errors.New("Pi nécessite l'isolation full : il n'a pas de mode serveur ; utilisez --isolation full")
	}
	if len(input.BrowserMCPs) > 0 {
		return errors.New("Pi ne prend pas en charge les connecteurs MCP navigateur")
	}

	caps := p.Capabilities()
	byInstance := make(map[string]plugin.InferenceEndpoint, len(input.Endpoints))
	for _, ep := range input.Endpoints {
		if err := plugin.ValidatePluginID(ep.InstanceID); err != nil {
			return fmt.Errorf("identifiant d'instance de fournisseur invalide : %w", err)
		}
		if _, dup := byInstance[ep.InstanceID]; dup {
			return fmt.Errorf("le fournisseur %q est configuré plusieurs fois", ep.InstanceID)
		}
		if !caps.SupportsProtocol(ep.Protocol) {
			return fmt.Errorf("Pi ne prend pas en charge le protocole %q du fournisseur %q", ep.Protocol, ep.InstanceID)
		}
		if agentutil.EffectiveGuestBaseURL(ep) == "" {
			return fmt.Errorf("le fournisseur %q n'indique aucune URL de base exploitable", ep.InstanceID)
		}
		if ep.RequiresKey && strings.TrimSpace(ep.GuestAPIKeyEnv) == "" {
			return fmt.Errorf("le fournisseur %q n'indique pas de variable d'environnement invitée pour sa clé API", ep.InstanceID)
		}
		byInstance[ep.InstanceID] = ep
	}

	if sel := strings.TrimSpace(input.SelectedModel); sel != "" {
		inst, modelID, ok := strings.Cut(sel, "/")
		if !ok || inst == "" || modelID == "" {
			return fmt.Errorf("référence de modèle invalide %q : format attendu <fournisseur>/<modèle>", sel)
		}
		if len(byInstance) > 0 {
			ep, exists := byInstance[inst]
			if !exists {
				ids := make([]string, 0, len(byInstance))
				for id := range byInstance {
					ids = append(ids, id)
				}
				sort.Strings(ids)
				return fmt.Errorf("le modèle %q référence un fournisseur non configuré %q (fournisseurs configurés : %s)", sel, inst, strings.Join(ids, ", "))
			}
			if model, found := ep.FindModel(modelID); found && !model.Capabilities.SupportsStreamingToolCalls() {
				note := strings.TrimSpace(model.Capabilities.StreamingToolCallsNote)
				if note == "" {
					note = "les appels d'outils en streaming sont instables pour ce modèle"
				}
				return fmt.Errorf("%s. Ce modèle est écarté pour Pi : choisissez un autre modèle principal", note)
			}
		}
	}

	for _, c := range input.MCPConnectors {
		if strings.TrimSpace(c.Name) == "" || strings.TrimSpace(c.Endpoint) == "" {
			return errors.New("un connecteur MCP distant Pi exige un nom et une URL")
		}
	}
	return nil
}

// DefaultModel selects the first streaming-reliable default model (or first
// streaming-reliable model) across endpoints.
func (p *Plugin) DefaultModel(endpoints []plugin.InferenceEndpoint) string {
	return agentutil.DefaultModelFromEndpoints(endpoints, func(m plugin.ModelSpec) bool {
		return m.Capabilities.SupportsStreamingToolCalls()
	})
}

// BuildGuestSpec renders Pi's managed models.json, settings.json, mcp.json,
// prep script, readiness probe, and status extension without raw secrets.
func (p *Plugin) BuildGuestSpec(input plugin.AgentRenderInput) (plugin.AgentGuestSpec, error) {
	if err := p.ValidateSelection(input); err != nil {
		return plugin.AgentGuestSpec{}, err
	}
	modelsJSON, err := ComposeModelsConfig(input)
	if err != nil {
		return plugin.AgentGuestSpec{}, err
	}
	settingsJSON, err := ComposeSettingsConfig()
	if err != nil {
		return plugin.AgentGuestSpec{}, err
	}
	mcpJSON, err := ComposeMCPConfig(input.MCPConnectors)
	if err != nil {
		return plugin.AgentGuestSpec{}, err
	}
	fingerprint := ConfigFingerprint(modelsJSON, settingsJSON, mcpJSON)
	prepScript := string(piGuestPrepScript)

	bootEnv := map[string]string{
		VersionEnv:           Version,
		ModelsEnv:            modelsJSON,
		SettingsEnv:          settingsJSON,
		MCPEnv:               mcpJSON,
		ConfigFingerprintEnv: fingerprint,
		SkipVersionCheckEnv:  "1",
	}

	readinessProbe := fmt.Sprintf(
		`[ -f %s ] && [ "$(pi --version 2>&1)" = "%s" ] && [ -f %s ] && [ "$(cat %s 2>/dev/null)" = "${%s:-}" ]`,
		guestToolchainMarker, Version, guestPiConfigMarker, guestPiConfigMarker, ConfigFingerprintEnv,
	)

	digest := computeConfigDigest(Version, fingerprint, prepScript)
	return plugin.AgentGuestSpec{
		BootEnv:          bootEnv,
		PrepScript:       prepScript,
		ReadinessProbe:   readinessProbe,
		ServerEntrypoint: nil,
		GuestLogPath:     GuestLogPath,
		NeedsBrowser:     false,
		ConfigDigest:     digest,
		SkillsDir:        GuestSkillsDir,
		StatusBarTarget:  GuestStatusBarTarget,
		StatusBarFiles: map[string][]byte{
			"index.ts": append([]byte(nil), piStatusExtensionTS...),
		},
	}, nil
}

// LaunchInteractive validates the selection, probes for saved Pi sessions in
// the guest, and attaches Pi's TUI with --model (resolved to wire API model ID)
// and --continue when prior sessions exist.
func (p *Plugin) LaunchInteractive(ctx context.Context, sess plugin.GuestSession, input plugin.AgentRenderInput) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if sess == nil {
		return errors.New("session invitée requise pour lancer Pi")
	}
	if err := p.ValidateSelection(input); err != nil {
		return err
	}
	if _, err := ComposeModelsConfig(input); err != nil {
		return err
	}

	ws := strings.TrimSpace(sess.WorkspacePath())
	if ws == "" {
		ws = "/workspace"
	}

	var args []string
	if ref := ResolveWireModelRef(input); ref != "" {
		args = append(args, "--model", ref)
	}
	if res, err := sess.ExecShell(ctx, guestSessionProbe); err == nil && strings.TrimSpace(res.Stdout) != "" {
		args = append(args, "--continue")
	}

	return sess.ExecInteractive(ctx, ws, map[string]string{SkipVersionCheckEnv: "1"}, "pi", args...)
}

// ACPCommand always fails closed because Pi does not implement ACP.
func (p *Plugin) ACPCommand(plugin.AgentRenderInput) (string, []string, error) {
	return "", nil, errors.New("Pi ne prend pas en charge le protocole ACP")
}

func computeConfigDigest(version, fingerprint, prepScript string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		PluginID,
		version,
		fingerprint,
		prepScript,
	}, "\x00")))
	return hex.EncodeToString(sum[:])
}
