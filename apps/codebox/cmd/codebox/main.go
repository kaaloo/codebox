// Command codebox is a single Go binary that replaces the original justfile.
// It manages an OpenCode or Pi sandbox in Microsandbox or agent-vm.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/gatewayclient"
	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func main() {
	code, err := run(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "codebox:", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func run(args []string) (int, error) {
	return runWithInvocation(InvocationContext{}, args)
}

func resolveStartupLocale(flagLang string, lookup func(string) (string, bool)) (i18n.ResolvedLocale, error) {
	if strings.TrimSpace(flagLang) != "" {
		return resolveCLILocale(flagLang, "", lookup)
	}
	if lookup != nil {
		if v, ok := lookup(i18n.EnvLang); ok && strings.TrimSpace(v) != "" {
			return resolveCLILocale("", "", lookup)
		}
	}
	var userLang string
	if settingsPath, err := core.UserSettingsPath(); err == nil {
		us, rerr := core.ReadUserSettings(settingsPath)
		if rerr != nil {
			if errors.Is(rerr, core.ErrInvalidLanguage) {
				return i18n.ResolvedLocale{}, rerr
			}
		} else {
			userLang = us.Language
		}
	}
	return resolveCLILocale(flagLang, userLang, lookup)
}

func resolveCLILocale(flagLang, userLang string, lookup func(string) (string, bool)) (i18n.ResolvedLocale, error) {
	resolved, err := i18n.ResolveLocale(i18n.ResolveInput{
		Flag: flagLang,
		User: userLang,
		Env:  lookup,
	})
	if err != nil {
		if v := strings.TrimSpace(flagLang); v != "" {
			return i18n.ResolvedLocale{}, fmt.Errorf("--lang : langue non prise en charge %q (attendu : en ou fr)", v)
		}
		if lookup != nil {
			if v, ok := lookup(i18n.EnvLang); ok && strings.TrimSpace(v) != "" {
				return i18n.ResolvedLocale{}, fmt.Errorf("%s : langue non prise en charge %q (attendu : en ou fr)", i18n.EnvLang, strings.TrimSpace(v))
			}
		}
		if v := strings.TrimSpace(userLang); v != "" {
			return i18n.ResolvedLocale{}, fmt.Errorf("paramètres utilisateur.language : langue non prise en charge %q (attendu : en ou fr)", v)
		}
		return i18n.ResolvedLocale{}, fmt.Errorf("langue non prise en charge (attendu : en ou fr)")
	}
	return resolved, nil
}

func runWithInvocation(baseInv InvocationContext, args []string) (int, error) {
	// Hidden flag for CI (msb-runtime-watch workflow): prints the Microsandbox
	// SDK version the binary embeds, without touching config or runtimes.
	if len(args) == 1 && args[0] == "-print-msb-sdk-version" {
		v := codebox.MSBSDKVersion()
		if v == "" {
			return 1, codebox.ErrMicrosandboxNotCompiled
		}
		fmt.Println(v)
		return 0, nil
	}

	// The detached statistics flusher is a hidden subcommand: it never
	// blocks the wizard that started it, and it re-checks consent before
	// sending anything.
	if len(args) > 0 && args[0] == codebox.StatsFlushCommand {
		_ = codebox.FlushStats(context.Background(), codebox.DefaultFS, codebox.DefaultStateDir())
		return 0, nil
	}

	// Parse arguments before any config load: `config explain` reports the
	// resolver's view (flags > CODEBOX_* env > project > user > default) using
	// the process environment exactly as the user set it.
	parsed, err := parseArgs(args)
	if err != nil {
		return 2, err
	}
	resolvedLocale, err := resolveStartupLocale(parsed.lang, os.LookupEnv)
	if err != nil {
		return 2, err
	}
	i18n.SetLocale(resolvedLocale.Tag)
	var acpOutput *os.File
	if parsed.action == "acp" {
		acpOutput = os.Stdout
		os.Stdout = os.Stderr
		defer func() { os.Stdout = acpOutput }()
	}
	inv, err := newInvocation(baseInv.Registry, parsed.credentialStore, false)
	if err != nil {
		return 2, err
	}
	if baseInv.ExplicitStore != "" || baseInv.Fallback {
		inv, err = inv.WithCredentialStore(baseInv.ExplicitStore, baseInv.Fallback)
		if err != nil {
			return 2, err
		}
	}
	if baseInv.SecretSource != "" {
		inv.SecretSource = baseInv.SecretSource
	}
	if parsed.action == "mcp" {
		return mcpCommand(parsed.mcpArgs)
	}

	if parsed.action == "config" {
		return configCmdWithInvocation(inv, parsed)
	}
	if parsed.action == "ports" {
		return portsCommand(parsed.portsArgs)
	}
	if parsed.action == "secrets" {
		return secretsCmdWithInvocation(inv, parsed.secretsArgs)
	}
	// auth runs before any config load: credential operations must not
	// depend on a workspace or a resolved runtime.
	if parsed.action == "auth" {
		return authCmdWithInvocation(inv, parsed.authArgs)
	}
	// setup runs before any config load: a first-run wizard must not depend
	// on a resolved runtime (P11).
	if parsed.action == "setup" {
		return setupCmdWithInvocation(inv, parsed.setupArgs)
	}
	// stats manages the product-statistics consent and the local queue. It
	// needs no project config and must work before any credential resolves.
	if parsed.action == "stats" {
		return statsCmd(parsed.statsArgs)
	}
	// plugins prints the compiled-in plugin inventory and defaults without
	// requiring a project or credentials.
	if parsed.action == "plugins" {
		return pluginsCmdWithInvocation(inv, parsed.pluginsArgs)
	}

	cfg := codebox.LoadConfigEnvQuiet()
	cfg.GuestCredentialsAcknowledged = parsed.ackGuestCreds
	if parsed.networkMode != "" {
		mode, err := codebox.ParseNetworkMode(parsed.networkMode)
		if err != nil {
			return 2, err
		}
		cfg.NetworkMode = mode
		cfg.NetworkModeErr = nil
	}
	if parsed.version {
		printBuildInfo()
		return 0, nil
	}

	// Project identity (P05/P06): the backends are bound to the current
	// project's instance so lifecycle operations are project-scoped. A
	// missing registry entry is not an error here — discovery derives the
	// deterministic instance name; registration happens at first start.
	pc, projErr := codebox.DiscoverProject(".")
	instance := ""
	if projErr == nil {
		instance = pc.InstanceName()
	}
	// The project credentialRef is read from the discovered root, not from
	// cwd: invoked from a subdirectory of a worktree, a cwd-relative read
	// would miss the manifest and silently inject the user-level credential.
	projectRoot := "."
	if projErr == nil {
		projectRoot = pc.Root
	}
	manualRecovery := parsed.action == "update" && updateCommandSkipsStartupRecovery(parsed.updateArgs)
	if projErr == nil && (parsed.action == "init" || parsed.action == "update" || isLaunchAction(parsed.action)) && !manualRecovery {
		if err := codebox.RecoverProjectUpdate(codebox.DefaultFS, projectRoot); err != nil {
			return 1, fmt.Errorf("impossible de récupérer la mise à jour des dépendances du projet : %w\nSi la récupération a refusé de modifier les fichiers gérés, inspectez le journal et lancez 'codebox update --recover --rollback' pour restaurer la paire précédente à partir des sauvegardes", err)
		}
	}
	if parsed.action == "update" {
		if projErr != nil {
			return 2, fmt.Errorf("update exige un dossier de projet configuré : %w", projErr)
		}
		return updateCmd(parsed.updateArgs, projectRoot)
	}
	// The sealed transfer source (P22/P12).
	cfg = withProjectRootAsWorkspaceSource(cfg, pc, projErr)
	if isLaunchAction(parsed.action) || parsed.action == "workspace" {
		if warn := workspaceDirOverrideWarning(cfg, pc, projErr); warn != "" {
			fmt.Fprint(os.Stderr, warn)
		}
	}
	// A project with no configuration yet is offered one before the guest is
	// built (P12): the launch would otherwise pick every default silently, and
	// the choices it made would be invisible until someone read the review.
	// Read-only actions are never gated on it.
	if projErr == nil && isLaunchAction(parsed.action) {
		// configured is belt-and-braces: every false path also returns an
		// error, but a future caller must not read "no error" as "go ahead".
		configured, code, err := offerProjectInitWithInvocation(inv, projectRoot, parsed)
		if err != nil || !configured {
			return code, err
		}
	}
	if projErr == nil && isLaunchAction(parsed.action) {
		packages, skillIDs, managed, localOnly, err := codebox.LoadProjectSkillState(codebox.DefaultFS, projectRoot, codebox.DefaultStateDir(), instance)
		if err != nil {
			return 1, fmt.Errorf("impossible de résoudre les skills pinnées du projet avant de modifier le runtime : %w", err)
		}
		cfg.ProjectSkills = packages
		cfg.ProjectSkillIDs = skillIDs
		cfg.ProjectSkillsManaged = managed
		cfg.ProjectSkillsLocalOnly = localOnly
	}
	// The GitHub origin is non-secret metadata. Resolve it only when this
	// project has a host-local approval for the optional GitHub binding; a
	// repository remote alone must never activate guest credentials.
	if projErr == nil && isLaunchAction(parsed.action) {
		remote, err := projectGitHubRemote(projectRoot, codebox.DefaultStateDir(), instance)
		if err != nil {
			return 1, fmt.Errorf("le flux GitHub approuvé ne peut pas utiliser l'origine de ce projet ; aucune modification du runtime n'a été faite : %w", err)
		} else {
			cfg.GitHubRemote = remote
		}
	}
	reg := inv.Registry
	// The project manifest's runtime and isolation choices (P12b). They are
	// applied here, after discovery, because they are resolved from the
	// discovered root; the flag and the exported CODEBOX_* variables still win,
	// per the configuration contract (#29). Resolving them before any backend is
	// constructed is what makes them effective rather than merely displayed.
	manifestRuntime, manifestIsolation := projectRuntimeIsolation(projectRoot)
	// The coding agent (#176). Like the runtime and isolation, it is resolved
	// after discovery and before any backend is constructed: the backends read
	// cfg.Harness when they are built.
	harness, harnessErr := resolveHarnessSelection(reg, parsed.agent, projectRoot)
	if harnessErr != nil {
		if isLaunchAction(parsed.action) {
			return 2, harnessErr
		}
		fmt.Fprintf(os.Stderr, "Attention : %v ; utilisation de l'agent par défaut\n", harnessErr)
	}
	cfg.Harness = harness
	var launch *codebox.LaunchUX
	if isLaunchAction(parsed.action) && runtimeUsesMicrosandbox(parsed.runtime, manifestRuntime) {
		launch = codebox.NewLaunchUX(projectRoot, harness.DisplayName())
		launch.TimingStore = codebox.DefaultLaunchTimingStore()
	}
	// Resolve the isolation level before any backend is constructed: the
	// backends read cfg.Isolation at construction time, so applying the flag
	// afterwards would leave them in the wrong mode.
	cfg, isoErr := applyIsolation(cfg, parsed.isolation, manifestIsolation)
	// A harness without a server mode cannot run in backend isolation. The
	// pair is checked as soon as both are known, so the refusal happens before
	// a guest is created rather than when the launch finds nothing to attach to.
	if isoErr == nil {
		if err := codebox.ValidateHarnessIsolation(cfg.EffectiveHarness(), cfg.Isolation); err != nil {
			if isLaunchAction(parsed.action) {
				return 2, err
			}
			fmt.Fprintf(os.Stderr, "Attention : %v\n", err)
		}
	}
	// Guest sizing and plugin runtime config (user defaults.runtime.config ->
	// project manifest -> CODEBOX_* env -> flags). A malformed value is fatal
	// only where the guest would actually be created; read-only commands keep
	// working, which is when the user needs them.
	effectiveRuntime := codebox.RuntimeMicrosandbox
	if rt, rerr := codebox.ResolveRuntime(parsed.runtime, runtimePreferenceFromSources(manifestRuntime)); rerr == nil && rt != "" {
		effectiveRuntime = rt
	}
	cfg, resErr := applySandboxResourcesForRuntime(cfg, effectiveRuntime, projectRoot)
	if resErr != nil {
		if isLaunchAction(parsed.action) {
			return 1, resErr
		}
		fmt.Fprintf(os.Stderr, "Attention : %v ; utilisation du dimensionnement de sandbox par défaut\n", resErr)
	}
	if isLaunchAction(parsed.action) && effectiveRuntime == codebox.RuntimeMicrosandbox {
		cfg, resErr = enforceHostResourceLimits(cfg, projectRoot, launch)
		if resErr != nil {
			return 1, resErr
		}
	}
	cfg.CredentialRef = resolveCredentialRef(projectRoot)
	if resolvedInv, storeErr := inv.ResolveCredentialStore(); storeErr != nil {
		if parsed.credentialStore != "" || isLaunchAction(parsed.action) || parsed.action == "check" || parsed.action == "doctor" {
			return 2, storeErr
		}
	} else {
		inv = resolvedInv
		cfg.CredentialStore = inv.StoreScope
	}

	// Managed OpenCode configuration (P10): the model selection from the
	// typed resolver (CODEBOX_MODEL > manifest > user settings), the
	// composed OPENCODE_CONFIG_CONTENT carrying it, field conflicts
	// surfaced against the project config, and execution inputs gated
	// behind the host-local trust record.
	mcpSelection, mcpErr := resolveMCPSelection(projectRoot)
	if mcpErr != nil {
		if isLaunchAction(parsed.action) {
			return 1, fmt.Errorf("impossible de résoudre la sélection MCP gérée du projet : %w", mcpErr)
		}
		fmt.Fprintf(os.Stderr, "Attention : la sélection MCP gérée du projet est illisible (%v) ; poursuite sans elle\n", mcpErr)
	}
	modelSelection := resolveModelSelection(projectRoot)
	providerSettings, providerErr := resolveProviderSettingsAt(projectRoot)
	if providerErr != nil {
		if isLaunchAction(parsed.action) {
			return 1, fmt.Errorf("impossible de résoudre les plateformes d'inférence : %w", providerErr)
		}
		fmt.Fprintf(os.Stderr, "Attention : les plateformes d'inférence ne peuvent pas être résolues (%v) ; poursuite sans elles\n", providerErr)
	} else {
		for _, ps := range providerSettings {
			if _, perr := reg.Provider(string(ps.Kind)); perr != nil {
				providerErr = perr
				break
			}
		}
		if providerErr == nil {
			cfg.Providers, providerErr = codebox.ResolveProviders(providerSettings)
		}
		if providerErr != nil {
			if isLaunchAction(parsed.action) {
				return 1, fmt.Errorf("impossible de résoudre les plateformes d'inférence : %w", providerErr)
			}
			fmt.Fprintf(os.Stderr, "Attention : les plateformes d'inférence ne peuvent pas être résolues (%v) ; poursuite sans elles\n", providerErr)
		}
	}
	if isLaunchAction(parsed.action) {
		warnIfLocalModelServerUnreachable(cfg.Providers, launch)
	}
	var openAICompatModels []codebox.OpenAICompatibleModelConfig
	if hasDefaultOpenAICompatibleProvider(cfg.Providers) {
		openAICompatModels = resolveEnabledOpenAICompatibleModelsForProject(projectRoot, modelSelection)
	}
	overlay := codebox.ManagedOverlay{
		Model:                   modelSelection,
		Models:                  openAICompatModels,
		Providers:               resolveProviderOverlaysForProject(projectRoot, cfg.Providers, modelSelection),
		OpenAICompatibleEnabled: hasDefaultOpenAICompatibleProvider(cfg.Providers) && len(openAICompatModels) > 0,
		MCPConnectors:           mcpSelection,
		AllowWebTools:           cfg.NetworkMode.Effective().AllowsWebTools(),
	}
	if isLaunchAction(parsed.action) && runtimeUsesMicrosandbox(parsed.runtime, manifestRuntime) {
		switch cfg.NetworkMode.Effective() {
		case codebox.NetworkModeRegistries:
			fmt.Fprintln(os.Stderr, "Mode réseau temporaire : registries (registres de paquets autorisés en plus du mode strict ; webfetch/websearch désactivés). Un lancement standard revient en mode strict.")
		case codebox.NetworkModeOpen:
			fmt.Fprintln(os.Stderr, "Attention : mode réseau temporaire open (accès Internet public et webfetch/websearch autorisés pour cette session ; LAN privé bloqué). Un lancement standard revient en mode strict.")
		}
	}
	conflictMsg, err := opencodeConfigReview(projectRoot, overlay)
	startPath := isLaunchAction(parsed.action)
	if err != nil {
		// A malformed project config is fatal only on the paths that would
		// load it: read-only commands (stop, check, logs, shell) must keep
		// working on a project whose config is broken — that is exactly when
		// the user needs them.
		if !startPath {
			fmt.Fprintf(os.Stderr, "Attention : la configuration OpenCode du projet est illisible (%v) ; poursuite sans l'analyse des conflits\n", err)
		} else {
			return 1, err
		}
	}
	if conflictMsg != "" {
		if launch != nil && launch.Terminal {
			launch.AddWarning("des réglages OpenCode du projet sont remplacés par les réglages gérés ; détail : codebox config explain")
		} else {
			fmt.Fprintf(os.Stderr, "Attention : des champs OpenCode gérés diffèrent de la configuration du projet :\n%s\n", conflictMsg)
		}
	}
	// Trust gate (P10): project plugins and MCP commands execute code at
	// OpenCode config load, and Pi runs the project's own extensions and
	// settings at launch, so starting a runtime for this project requires
	// every execution input to be approved at its current content hash. A
	// changed file is a new decision, not an inherited one. Only start paths
	// are gated: stop, check, logs and shell operate on an existing guest.
	if startPath {
		if err := codebox.ValidateOpenCodeBackend(cfg); err != nil {
			return 2, err
		}
		if err := requireTrustedExecutionInputs(projectRoot); err != nil {
			return 1, err
		}
	}

	// bindings manages the host-local per-project credential binding
	// approvals (P09). It needs the project instance, so it runs after
	// discovery and before any runtime is constructed.
	if parsed.action == "bindings" {
		if projErr != nil {
			return 2, fmt.Errorf("bindings exige un dossier de projet : %v", projErr)
		}
		return bindingsCmdWithInvocation(inv, parsed.bindingsArgs, instance)
	}

	// models shows the validated provider model catalogues (P10). It runs
	// before any runtime is constructed and needs no project.
	if parsed.action == "models" {
		return modelsCmdWithInvocation(inv, parsed.modelsArgs)
	}

	// trust manages the host-local approval of execution-relevant project
	// inputs (P10). It runs before any runtime is constructed.
	if parsed.action == "trust" {
		if projErr != nil {
			return 2, fmt.Errorf("trust exige un dossier de projet : %v", projErr)
		}
		return trustCmd(parsed.trustArgs, pc.Root)
	}

	// init writes the minimal project configuration (P12b). It runs before
	// any runtime is constructed and needs only a directory, so a machine that
	// cannot run a guest yet can still be configured.
	if parsed.action == "init" {
		return initCmdWithInvocation(inv, forwardGlobalInitArgs(parsed))
	}

	// workspace manages the sealed guest workspace (P22): the transfer
	// manifest, the per-file re-inclusion decisions, the refresh, and the
	// reviewed change export. It needs the instance name, so it runs after
	// discovery like bindings; the transfer source is the configured
	// workspace dir, which discovery has already set.
	if parsed.action == "workspace" {
		if projErr != nil {
			return 2, fmt.Errorf("workspace exige un dossier de projet : %v", projErr)
		}
		wsRuntime := parsed.runtime
		if wsRuntime == "" {
			wsRuntime = runtimePreferenceFromSources(manifestRuntime)
		}
		return workspaceCmdWithInvocation(inv, parsed.workspaceArgs, cfg, wsRuntime, instance, projectRoot, overlay)
	}

	// These actions resolve their own target (or need none), so they must not be
	// gated on a configured runtime. check consumes the isolation level, so it
	// is the one action here that must surface a deferred isolation error.
	projectName := ""
	if projErr == nil {
		projectName = pc.Name
	}
	switch parsed.action {
	case "help":
		usage()
		return 0, nil
	case "version":
		printBuildInfo()
		return 0, nil
	case "stop":
		coreDisp, derr := buildCoreDispatcher(inv, cfg, "", instance, projectName, projectRoot, overlay, isTTY())
		if derr != nil {
			return 1, derr
		}
		if parsed.stopAll {
			_, err := coreDisp.StopAll(context.Background())
			return 0, err
		}
		_, err := coreDisp.Stop(context.Background())
		return 0, err
	case "check":
		if isoErr != nil {
			return 2, isoErr
		}
		coreDisp, derr := buildCoreDispatcher(inv, cfg, "", instance, projectName, projectRoot, overlay, false)
		if derr != nil {
			return 1, derr
		}
		return 0, coreDisp.Check(context.Background())
	}

	// Precedence: --runtime flag > CODEBOX_RUNTIME > project manifest > user
	// defaults > registry default.
	runtimePreference := runtimePreferenceFromSources(manifestRuntime)
	requestedRuntime := parsed.runtime
	if requestedRuntime == "" {
		requestedRuntime = runtimePreference
	}
	rtPlugin, err := reg.ResolveRuntime(requestedRuntime)
	if err != nil {
		return 2, err
	}
	// A typo in CODEBOX_ISOLATION must not block commands that never read it,
	// so it is validated only here, where the level is actually consumed.
	if isoErr != nil {
		return 2, isoErr
	}

	runtimeID := rtPlugin.Meta().ID
	switch parsed.action {
	case "doctor":
		coreDisp, derr := buildCoreDispatcher(inv, cfg, runtimeID, instance, projectName, projectRoot, overlay, false)
		if derr != nil {
			return 1, derr
		}
		code, err := coreLifecycleCmd(coreDisp, runtimeID, parsed.action, parsed.follow)
		reportLocalModelServerDoctor(os.Stdout, cfg.Providers)
		return code, err
	case "logs", "shell", "clean":
		coreDisp, derr := buildCoreDispatcher(inv, cfg, runtimeID, instance, projectName, projectRoot, overlay, isTTY())
		if derr != nil {
			return 1, derr
		}
		return coreLifecycleCmd(coreDisp, runtimeID, parsed.action, parsed.follow)
	}

	if isLaunchAction(parsed.action) {
		agPlugin, agErr := reg.ResolveAgent(string(cfg.EffectiveHarness()))
		if agErr != nil {
			return 2, agErr
		}
		if err := validateLaunchCompatibility(reg, rtPlugin, agPlugin, cfg, parsed.action, mcpSelection); err != nil {
			return 2, err
		}
	}
	if len(cfg.ProjectSkills) > 0 && rtPlugin.Capabilities().WorkspaceMode != plugins.WorkspaceSealed {
		return 2, fmt.Errorf("les skills du projet exigent un runtime à workspace isolé (%s ne le prend pas en charge) ; aucune modification du runtime n'a été faite", rtPlugin.Meta().DisplayName)
	}

	if launch != nil {
		launch.RecordModel(modelSelection)
		for _, model := range overlay.Models {
			if modelSelection == core.FormatModelRef(string(codebox.ProviderOpenAICompatible), model.ID) {
				launch.RecordModel(model.Name)
			}
		}
	}

	// Launch actions (start, restart, recreate, attach, acp) run strictly
	// through core.Dispatcher and Registered RuntimePlugin / AgentPlugin
	// instances without legacy dispatcher construction.
	coreDisp, sealedHost, derr := buildCoreLaunchDispatcher(
		context.Background(),
		inv,
		cfg,
		runtimeID,
		parsed.action,
		instance,
		projectName,
		projectRoot,
		projErr == nil,
		overlay,
		launch,
		parsed.action != "acp" && isTTY(),
	)
	if derr != nil {
		return 1, derr
	}

	switch parsed.action {
	case "acp":
		return acpCmdWithInvocation(inv, coreDisp, cfg, runtimeID, launch, overlay, os.Stdin, acpOutput, os.Stderr)
	case "attach":
		return attachCmd(coreDisp, sealedHost, cfg, runtimeID, instance, projectRoot, launch, overlay)
	case "start", "restart", "recreate":
		return lifecycleCmd(coreDisp, sealedHost, cfg, runtimeID, parsed.action, launch, overlay)
	default:
		return 2, fmt.Errorf("Argument inconnu : %s", parsed.action)
	}
}

// forwardGlobalInitArgs prepends explicit global plugin/mode flags parsed
// before the `init` subcommand (such as `codebox --agent pi --runtime agent-vm
// init --root /repo --yes`) so flag order never silently changes the persisted
// manifest.
func forwardGlobalInitArgs(parsed parsedArgs) []string {
	var out []string
	if parsed.runtime != "" {
		out = append(out, "--runtime", parsed.runtime)
	}
	if parsed.agent != "" {
		out = append(out, "--agent", parsed.agent)
	}
	if parsed.isolation != "" {
		out = append(out, "--isolation", parsed.isolation)
	}
	if parsed.credentialStore != "" {
		out = append(out, "--credential-store", parsed.credentialStore)
	}
	return append(out, parsed.initArgs...)
}

// resolveLaunchCredentialStore resolves the effective host credential store for
// launch and catalogue reads using the documented precedence:
// --credential-store flag > CODEBOX_CREDENTIAL_STORE > v3 user settings
// credentialStore > "" (default recorded / native-then-fallback chain).
// Non-empty selections are validated against reg (including any configured
// plugin config block) and normalized to the internal store scope ("native" or
// "file").
func resolveLaunchCredentialStore(reg *plugins.Registry, flagValue string) (string, error) {
	inv, err := newInvocation(reg, flagValue, false)
	if err != nil {
		return "", err
	}
	resolved, err := inv.ResolveCredentialStore()
	if err != nil {
		return "", err
	}
	return resolved.StoreScope, nil
}

// resolveProviderPluginEndpoints resolves each configured provider through its
// registered ProviderPlugin (applying plugin-owned Config JSON such as
// {"protocol":"openai-responses"}) so compatibility checks see the true
// inference protocol, host-loopback requirements, and capabilities.
func resolveProviderPluginEndpoints(reg *plugins.Registry, rt plugins.RuntimePlugin, providers []codebox.InferenceProvider) ([]plugins.InferenceEndpoint, map[string]plugins.ProviderCapabilities, error) {
	if len(providers) == 0 {
		var err error
		providers, err = codebox.ResolveProviders(nil)
		if err != nil {
			return nil, nil, err
		}
	}
	cfgs := make([]plugins.ProviderInstanceConfig, 0, len(providers))
	caps := make(map[string]plugins.ProviderCapabilities, len(providers))
	for _, p := range providers {
		kind := string(p.Kind)
		provPlugin, err := reg.Provider(kind)
		if err != nil {
			return nil, nil, err
		}
		caps[kind] = provPlugin.Capabilities()
		cfgs = append(cfgs, plugins.ProviderInstanceConfig{
			ID:            p.InstanceID(),
			Kind:          kind,
			Name:          p.Name,
			BaseURL:       p.BaseURL,
			CredentialRef: strings.TrimSpace(p.CredentialRef),
			Config:        p.Config,
		})
	}
	endpoints, err := core.ResolveProviderEndpoints(reg, rt, cfgs)
	if err != nil {
		return nil, nil, err
	}
	return endpoints, caps, nil
}

func validateLaunchCompatibility(reg *plugins.Registry, rtPlugin plugins.RuntimePlugin, agPlugin plugins.AgentPlugin, cfg codebox.Config, action string, mcpSelection []string) error {
	endpoints, providerCaps, err := resolveProviderPluginEndpoints(reg, rtPlugin, cfg.Providers)
	if err != nil {
		return fmt.Errorf("impossible de résoudre les plateformes d'inférence : %w", err)
	}
	return plugins.ValidateCompatibility(plugins.CompatibilityRequest{
		Runtime:                      rtPlugin,
		Agent:                        agPlugin,
		ProviderCaps:                 providerCaps,
		Endpoints:                    endpoints,
		Isolation:                    plugins.Isolation(cfg.Isolation),
		NetworkMode:                  plugins.NetworkMode(cfg.NetworkMode.Effective()),
		UseACP:                       action == "acp",
		UseRemoteMCP:                 len(mcpSelection) > 0,
		HasPorts:                     len(cfg.Ports) > 0,
		GuestCredentialsAcknowledged: cfg.GuestCredentialsAcknowledged,
	})
}

func runtimePreferenceFromSources(manifestRuntime codebox.Runtime) string {
	if v := strings.TrimSpace(os.Getenv(core.EnvRuntime)); v != "" {
		return v
	}
	if v := strings.TrimSpace(string(manifestRuntime)); v != "" {
		return v
	}
	if us, ok := currentUserSettings(); ok && strings.TrimSpace(us.DefaultRuntime) != "" {
		return strings.TrimSpace(us.DefaultRuntime)
	}
	return ""
}

func runtimeUsesMicrosandbox(runtimeFlag string, manifestRuntime codebox.Runtime) bool {
	preference := runtimePreferenceFromSources(manifestRuntime)
	rt, err := codebox.ResolveRuntime(runtimeFlag, preference)
	return err == nil && rt == codebox.RuntimeMicrosandbox
}

func resolveMCPSelection(projectRoot string) ([]string, error) {
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectRoot))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	ids, err := codebox.ValidateMCPConnectorIDs(manifest.MCPConnectors)
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// withProjectRootAsWorkspaceSource points the sealed transfer source at the
// discovered project root when the user has not configured one.
//
// Under the sealed model (P22) WORKSPACE_DIR is the source whose filtered
// content is transferred into the guest. The historical default (./workspace,
// an empty subdirectory) would provision a guest with nothing in it, and the
// user would see a working agent and an empty project rather than an error.
// An explicit WORKSPACE_DIR is always honoured as given, and a discovery
// failure leaves the configured value alone.
func withProjectRootAsWorkspaceSource(cfg codebox.Config, pc codebox.ProjectContext, projErr error) codebox.Config {
	if cfg.WorkspaceDirSet || projErr != nil {
		return cfg
	}
	cfg.WorkspaceDir = pc.Root
	return cfg
}

// workspaceDirOverrideWarning returns a prominent French warning when an
// explicit WORKSPACE_DIR points at a different directory than the discovered
// project root, and "" when there is no override or they match.
func workspaceDirOverrideWarning(cfg codebox.Config, pc codebox.ProjectContext, projErr error) string {
	if !cfg.WorkspaceDirSet || projErr != nil || strings.TrimSpace(pc.Root) == "" {
		return ""
	}
	if sameWorkspacePath(cfg.WorkspaceDir, pc.Root) {
		return ""
	}
	envName := cfg.WorkspaceDirEnv
	if envName == "" {
		envName = "WORKSPACE_DIR"
	}
	return fmt.Sprintf("Avertissement : la source du workspace est remplacée par %s=%s (racine du projet : %s)\n",
		envName, cfg.WorkspaceDir, pc.Root)
}

func sameWorkspacePath(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if ca == cb {
		return true
	}
	if ra, err := filepath.EvalSymlinks(ca); err == nil {
		ca = ra
	}
	if rb, err := filepath.EvalSymlinks(cb); err == nil {
		cb = rb
	}
	return ca == cb
}

type projectSecretHost interface {
	SetGatewayProjectSecrets(source codebox.ProjectSecretValueSource, manifest *codebox.ProjectSecretsManifest)
	SetProjectSecretSourceOverride(sourceID string)
}

// configureGatewayProjectSecrets resolves the effective project secret source
// (CODEBOX_SECRET_SOURCE > project manifest secrets.source), verifies the
// selected secret source plugin against reg (failing closed with
// plugin.ErrSecretSourceUnconfigured if absent or excluded at compile time),
// propagates any explicit override to host, and injects the remote value
// source when the gateway source is selected.
func configureGatewayProjectSecrets(host projectSecretHost, reg *plugins.Registry, projectRoot string) error {
	inv, err := newInvocation(reg, "", false)
	if err != nil {
		return err
	}
	return configureGatewayProjectSecretsWithInvocation(inv, host, projectRoot)
}

func configureGatewayProjectSecretsWithInvocation(inv InvocationContext, host projectSecretHost, projectRoot string) error {
	envSource := strings.TrimSpace(inv.SecretSource)
	if envSource == "" {
		envSource = strings.TrimSpace(os.Getenv(core.EnvSecretSource))
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectRoot))
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		manifest = codebox.ProjectManifest{}
	}
	if manifest.Secrets != nil {
		if err := codebox.ValidateProjectSecretsManifest(manifest.Secrets); err != nil {
			return err
		}
	}
	effective := envSource
	if effective == "" && manifest.Secrets != nil {
		effective = strings.TrimSpace(manifest.Secrets.Source)
		if effective == "" && strings.TrimSpace(manifest.Secrets.ProjectID) != "" {
			effective = "gateway"
		}
	}
	if effective == "" {
		return nil
	}
	inv, err = inv.EnsureRegistry()
	if err != nil {
		return err
	}
	srcPlugin, serr := inv.Registry.SecretSource(effective)
	if serr != nil {
		return fmt.Errorf("%w : %w", plugins.ErrSecretSourceUnconfigured, serr)
	}
	if srcPlugin.Meta().ID == "local" {
		if host != nil {
			host.SetProjectSecretSourceOverride("local")
		}
		return nil
	}
	if srcPlugin.Meta().ID != "gateway" {
		return fmt.Errorf("%w : la source de secrets de projet %q n'est pas prise en charge par ce runtime", plugins.ErrSecretSourceUnconfigured, effective)
	}
	if manifest.Secrets == nil || strings.TrimSpace(manifest.Secrets.ProjectID) == "" {
		return fmt.Errorf("%w : la source de secrets %q exige secrets.config.projectId dans le manifeste du projet", plugins.ErrSecretSourceUnconfigured, effective)
	}
	if host != nil && envSource != "" {
		host.SetProjectSecretSourceOverride("gateway")
	}
	store := codebox.DefaultCredentialStore()
	if store == nil {
		return fmt.Errorf("aucun trousseau natif n'est disponible pour la session de passerelle ; lancez codebox secrets login")
	}
	source, _, err := gatewayclient.BuildRuntimeValueSource(context.Background(), manifest.Secrets.ProjectID, store, nil)
	if err != nil {
		return err
	}
	if host != nil {
		host.SetGatewayProjectSecrets(source, manifest.Secrets)
	}
	return nil
}

// applyIsolation resolves the effective isolation level: an explicit flag
// wins, then an exported CODEBOX_ISOLATION, then the project manifest's choice,
// then user defaults, then the built-in default. A project or user value only
// decides when nothing higher does, so a one-off `--isolation backend` still
// overrides what the project recorded. It exists as a separate step because the
// backends read cfg.Isolation when they are constructed: resolving the level
// after building the dispatcher would leave them in the wrong mode.
func applyIsolation(cfg codebox.Config, flag string, project codebox.Isolation) (codebox.Config, error) {
	preference, preferenceErr := cfg.Isolation, cfg.IsolationErr
	if strings.TrimSpace(os.Getenv(core.EnvIsolation)) == "" {
		if project != "" {
			preference, preferenceErr = project, nil
		} else if us, ok := currentUserSettings(); ok && strings.TrimSpace(us.DefaultIsolation) != "" {
			preference, preferenceErr = codebox.Isolation(strings.TrimSpace(us.DefaultIsolation)), nil
		}
	}
	iso, err := codebox.ResolveIsolationLevel(flag, preference, preferenceErr)
	if err != nil {
		return cfg, err
	}
	cfg.Isolation = iso
	// The level is resolved now, so a deferred env error would be stale.
	cfg.IsolationErr = nil
	return cfg, nil
}

// projectRuntimeIsolation reads the project manifest's runtime and isolation
// choices, returning empty values when there is no manifest. A malformed value
// is left for the consumer to reject: ResolveRuntime and ResolveIsolation
// already produce the messages for an unknown name.
func projectRuntimeIsolation(projectRoot string) (codebox.Runtime, codebox.Isolation) {
	pm, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectRoot))
	if err != nil {
		return "", ""
	}
	return codebox.Runtime(pm.Runtime), codebox.Isolation(pm.Isolation)
}

// parsedArgs is the result of a single pass over argv. Commands, plugin flags
// (--runtime, --agent, --credential-store), isolation, network, and version
// flags may appear in any order.
type parsedArgs struct {
	// action is "attach" (the default) or one of the named commands.
	action string
	// runtime is the raw --runtime <id> value, or "".
	runtime string
	// agent is the raw --agent <id> value, or "".
	agent string
	// credentialStore is the raw --credential-store <id> value, or "".
	credentialStore string
	// isolation is the raw --isolation value (backend or full), or "".
	isolation string
	// networkMode is the raw --network value (strict, registries, open), or "".
	networkMode string
	// lang is the raw --lang value (en, fr, or BCP-47 variant), or "".
	lang string
	// stopAll records the explicit --all flag: `stop --all` stops every
	// managed instance, not just the current project's (P06).
	stopAll bool
	// follow records the explicit logs --follow flag. Finite output is the
	// default so pipes and one-shot diagnostics always terminate.
	follow bool
	// ackGuestCreds records --acknowledge-guest-credentials (P09): required
	// to start a plaintext-credential runtime such as agent-vm.
	ackGuestCreds bool
	version       bool
	// configArgs holds the words after the config command.
	configArgs []string
	portsArgs  []string
	// authArgs holds the words after the auth command.
	authArgs []string
	// bindingsArgs holds the words after the bindings command.
	bindingsArgs []string
	// trustArgs holds the words after the trust command.
	trustArgs []string
	// modelsArgs holds the words after the models command.
	modelsArgs []string
	// workspaceArgs holds the words after the workspace command.
	workspaceArgs []string
	secretsArgs   []string
	// mcpArgs holds the words belonging to the mcp command; global flags are
	// still parsed around it by the shared argument pass.
	mcpArgs []string
	// initArgs holds the words after the init command.
	initArgs []string
	// setupArgs holds the words after the setup command.
	setupArgs []string
	// statsArgs holds the words after the stats command.
	statsArgs []string
	// updateArgs holds the words after the update command.
	updateArgs []string
	// pluginsArgs holds the words after the plugins command.
	pluginsArgs []string
}

// actionNames lists the commands that can be typed. It deliberately excludes
// "code": a bare invocation launches the selected runtime (Microsandbox/full
// by default), so there is no such command to type. "version" is accepted as a
// convenience beyond the TypeScript CLI, which exposes only -V/--version.
var actionNames = map[string]bool{
	"start": true, "stop": true, "check": true, "logs": true, "shell": true,
	"restart": true, "recreate": true, "clean": true, "doctor": true,
	"help": true, "version": true, "config": true, "acp": true,
	"ports": true,
	"auth":  true, "bindings": true,
	"workspace": true,
	"init":      true,
	"update":    true,
}

func consumeFlagValue(args []string, i *int, flag, missingMsg string) (string, error) {
	a := args[*i]
	value := ""
	if a == flag {
		if *i+1 >= len(args) || strings.HasPrefix(args[*i+1], "-") {
			return "", fmt.Errorf("%s", missingMsg)
		}
		*i++
		value = args[*i]
	} else {
		value = strings.TrimPrefix(a, flag+"=")
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("%s", missingMsg)
	}
	return value, nil
}

// parseArgs runs a single pass over argv accepting commands and plugin/mode
// flags in any order, rejecting legacy boolean runtime flags and unknown
// options rather than ignoring them.
func parseArgs(args []string) (parsedArgs, error) {
	var p parsedArgs
	actionSet := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--microsandbox" || a == "--agent-vm":
			target := strings.TrimPrefix(a, "--")
			return p, fmt.Errorf("l'option %s a été supprimée ; utilisez '--runtime %s'", a, target)
		case a == "--runtime" || strings.HasPrefix(a, "--runtime="):
			value, err := consumeFlagValue(args, &i, "--runtime", "--runtime exige un identifiant de runtime (ex. microsandbox ou agent-vm)")
			if err != nil {
				return p, err
			}
			if p.runtime != "" && p.runtime != value {
				return p, fmt.Errorf("Sélectionnez exactement un runtime.")
			}
			p.runtime = value
		case a == "--agent" || strings.HasPrefix(a, "--agent="):
			value, err := consumeFlagValue(args, &i, "--agent", "--agent exige un identifiant d'agent (ex. opencode ou pi)")
			if err != nil {
				return p, err
			}
			if p.agent != "" && p.agent != value {
				return p, fmt.Errorf("Sélectionnez exactement un agent.")
			}
			p.agent = value
		case a == "--credential-store" || strings.HasPrefix(a, "--credential-store="):
			value, err := consumeFlagValue(args, &i, "--credential-store", "--credential-store exige un identifiant de trousseau")
			if err != nil {
				return p, err
			}
			if p.credentialStore != "" && p.credentialStore != value {
				return p, fmt.Errorf("Sélectionnez exactement un trousseau d'identifiants.")
			}
			p.credentialStore = value
		case a == "--isolation" || strings.HasPrefix(a, "--isolation="):
			value, err := consumeFlagValue(args, &i, "--isolation", "--isolation exige une valeur : backend ou full")
			if err != nil {
				return p, err
			}
			if p.isolation != "" && p.isolation != value {
				return p, fmt.Errorf("Sélectionnez exactement un niveau d'isolation.")
			}
			p.isolation = value
		case a == "--network" || strings.HasPrefix(a, "--network="):
			value, err := consumeFlagValue(args, &i, "--network", "--network exige une valeur : strict, registries ou open")
			if err != nil {
				return p, err
			}
			if p.networkMode != "" && p.networkMode != value {
				return p, fmt.Errorf("Sélectionnez exactement un mode réseau.")
			}
			p.networkMode = value
		case a == "--lang" || strings.HasPrefix(a, "--lang="):
			value, err := consumeFlagValue(args, &i, "--lang", "--lang exige une langue : en ou fr")
			if err != nil {
				return p, err
			}
			if p.lang != "" && p.lang != value {
				return p, fmt.Errorf("Sélectionnez exactement une langue.")
			}
			p.lang = value
		case a == "-h" || a == "--help":
			p.action = "help"
			actionSet = true
		case a == "-V" || a == "--version" || a == "-v":
			p.version = true
		case a == "--all":
			if p.stopAll {
				return p, fmt.Errorf("--all ne peut être fourni qu'une fois")
			}
			p.stopAll = true
		case a == "--follow":
			if p.follow {
				return p, fmt.Errorf("--follow ne peut être fourni qu'une fois")
			}
			p.follow = true
		case a == "--acknowledge-guest-credentials":
			p.ackGuestCreds = true
		case a == "config" && !actionSet:
			p.action = "config"
			actionSet = true
			// Everything after the config command belongs to it.
			p.configArgs = args[i+1:]
			return p, nil
		case a == "ports" && !actionSet:
			p.action = "ports"
			actionSet = true
			p.portsArgs = args[i+1:]
			return p, nil
		case a == "secrets" && !actionSet:
			p.action = "secrets"
			actionSet = true
			p.secretsArgs = args[i+1:]
			return p, nil
		case a == "auth" && !actionSet:
			p.action = "auth"
			actionSet = true
			// Everything after the auth command belongs to it.
			p.authArgs = args[i+1:]
			return p, nil
		case a == "bindings" && !actionSet:
			p.action = "bindings"
			actionSet = true
			// Everything after the bindings command belongs to it.
			p.bindingsArgs = args[i+1:]
			return p, nil
		case a == "workspace" && !actionSet:
			p.action = "workspace"
			actionSet = true
			// Everything after the workspace command belongs to it.
			p.workspaceArgs = args[i+1:]
			return p, nil
		case a == "init" && !actionSet:
			p.action = "init"
			actionSet = true
			// Everything after the init command belongs to it.
			p.initArgs = args[i+1:]
			return p, nil
		case a == "trust" && !actionSet:
			p.action = "trust"
			actionSet = true
			// Everything after the trust command belongs to it.
			p.trustArgs = args[i+1:]
			return p, nil
		case a == "models" && !actionSet:
			p.action = "models"
			actionSet = true
			// Everything after the models command belongs to it.
			p.modelsArgs = args[i+1:]
			return p, nil
		case a == "setup" && !actionSet:
			p.action = "setup"
			actionSet = true
			// Everything after the setup command belongs to it.
			p.setupArgs = args[i+1:]
			return p, nil
		case a == "stats" && !actionSet:
			p.action = "stats"
			actionSet = true
			p.statsArgs = args[i+1:]
			return p, nil
		case a == "update" && !actionSet:
			p.action = "update"
			actionSet = true
			// Everything after the update command belongs to it.
			p.updateArgs = args[i+1:]
			return p, nil
		case a == "plugins" && !actionSet:
			p.action = "plugins"
			actionSet = true
			p.pluginsArgs = args[i+1:]
			return p, nil
		case a == "mcp" && !actionSet:
			p.action = "mcp"
			actionSet = true
		case p.action == "mcp":
			p.mcpArgs = append(p.mcpArgs, a)
		case actionNames[a] && !actionSet:
			p.action = a
			actionSet = true
		case a == "code":
			return p, fmt.Errorf("La commande 'code' a été supprimée : lancez 'codebox' sans commande pour démarrer le runtime sélectionné (Microsandbox/full par défaut).")
		default:
			return p, fmt.Errorf("Argument inconnu : %s", a)
		}
	}
	if p.action == "" {
		p.action = "attach"
	}
	if p.follow && p.action != "logs" {
		return p, fmt.Errorf("--follow est réservé à la commande logs")
	}
	return p, nil
}

// resolveCredentialRef applies the credential-reference precedence (P09):
// CODEBOX_CREDENTIAL_REF > project manifest credentialRef > user settings
// credentialRef. The manifest is read from the discovered project root, not
// from cwd: invoked from a subdirectory of a worktree, a cwd-relative read
// would miss it and silently inject the user-level credential into that
// project's sandbox. Reads are best-effort: a missing file means "no
// reference", and a malformed one is reported by `config explain`, not by
// every command that might start a runtime.
func resolveCredentialRef(projectRoot string) string {
	if v := strings.TrimSpace(os.Getenv("CODEBOX_CREDENTIAL_REF")); v != "" {
		return v
	}
	if pm, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectRoot)); err == nil && pm.CredentialRef != "" {
		return pm.CredentialRef
	}
	return resolveUserCredentialRef()
}

func resolveUserCredentialRef() string {
	if path, err := codebox.UserSettingsPath(); err == nil {
		if us, err := codebox.ReadUserSettings(codebox.DefaultFS, path); err == nil {
			return us.CredentialRef
		}
	}
	return ""
}

// usesDefaultOpenAICompatibleProviderAt reports whether projectRoot uses the
// default OpenAI-compatible endpoint (as opposed to a custom endpoint or other
// providers). Curated alias conversion applies only to the default provider so
// custom endpoints keep their raw API model IDs intact.
func usesDefaultOpenAICompatibleProviderAt(projectRoot string) bool {
	settings, err := resolveProviderSettingsAt(projectRoot)
	if err != nil {
		return true
	}
	providers, err := codebox.ResolveProviders(settings)
	if err != nil {
		return true
	}
	return hasDefaultOpenAICompatibleProvider(providers)
}

// resolveModelSelection applies the model precedence (P10):
// CODEBOX_MODEL > project manifest > user settings. Empty means the
// embedded default, which the overlay applies itself.
func resolveModelSelection(projectRoot string) string {
	normalize := func(model string) string {
		if usesDefaultOpenAICompatibleProviderAt(projectRoot) {
			return canonicalOpenAICompatibleModelRef(model)
		}
		return model
	}
	if v := strings.TrimSpace(os.Getenv("CODEBOX_MODEL")); v != "" {
		return normalize(v)
	}
	if pm, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectRoot)); err == nil && pm.Model != "" {
		return normalize(pm.Model)
	}
	if path, err := codebox.UserSettingsPath(); err == nil {
		if us, err := codebox.ReadUserSettings(codebox.DefaultFS, path); err == nil && us.DefaultModel != "" {
			return normalize(us.DefaultModel)
		}
	}
	return ""
}

// resolveHarnessSelection applies the coding agent precedence:
// --agent flag > CODEBOX_AGENT > project manifest > user defaults > registry
// default. An unknown or excluded agent plugin fails closed rather than
// falling back silently.
func resolveHarnessSelection(reg *plugins.Registry, flagAgent, projectRoot string) (codebox.Harness, error) {
	selected := strings.TrimSpace(flagAgent)
	if selected == "" {
		selected = strings.TrimSpace(os.Getenv(core.EnvAgent))
	}
	if selected == "" {
		if pm, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectRoot)); err == nil && strings.TrimSpace(pm.Harness) != "" {
			selected = strings.TrimSpace(pm.Harness)
		}
	}
	if selected == "" {
		if us, ok := currentUserSettings(); ok && strings.TrimSpace(us.DefaultAgent) != "" {
			selected = strings.TrimSpace(us.DefaultAgent)
		}
	}
	if reg != nil {
		ag, err := reg.ResolveAgent(selected)
		if err != nil {
			return "", err
		}
		return codebox.ResolveHarness(ag.Meta().ID)
	}
	return codebox.ResolveHarness(selected)
}

// resolveProviderSettings reads the connected platforms from the user
// settings. An empty list means the default OpenAI-compatible configuration,
// which the engine applies as its default.
func resolveProviderSettings() ([]codebox.ProviderSettings, error) {
	path, err := codebox.UserSettingsPath()
	if err != nil {
		return nil, err
	}
	us, err := codebox.ReadUserSettings(codebox.DefaultFS, path)
	if err != nil {
		return nil, err
	}
	return us.Providers, nil
}

// resolveProviderSettingsAt applies the project's provider contract when one is
// recorded, falling back to machine settings for existing projects. The legacy
// project credentialRef remains an OpenAI-compatible default; an explicit
// per-provider reference takes precedence over it.
func resolveProviderSettingsAt(projectRoot string) ([]codebox.ProviderSettings, error) {
	settings, err := resolveProviderSettings()
	if err != nil {
		return nil, err
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectRoot))
	if err != nil {
		if os.IsNotExist(err) {
			return settings, nil
		}
		return nil, err
	}
	if len(manifest.Providers) > 0 {
		candidate := append([]codebox.ProviderSettings(nil), manifest.Providers...)
		if ref := strings.TrimSpace(manifest.CredentialRef); ref != "" {
			for i := range candidate {
				id := strings.TrimSpace(candidate[i].ID)
				if candidate[i].Kind == codebox.ProviderOpenAICompatible && (id == "" || id == string(codebox.ProviderOpenAICompatible)) && strings.TrimSpace(candidate[i].CredentialRef) == "" {
					candidate[i].CredentialRef = ref
				}
			}
		}
		if err := codebox.ValidateProjectProviders(candidate, settings); err != nil {
			return nil, err
		}
		return candidate, nil
	}
	if ref := strings.TrimSpace(manifest.CredentialRef); ref != "" {
		if len(settings) == 0 {
			settings = codebox.DefaultProviderSettings()
		}
		for i := range settings {
			id := strings.TrimSpace(settings[i].ID)
			if settings[i].Kind == codebox.ProviderOpenAICompatible && (id == "" || id == string(codebox.ProviderOpenAICompatible)) && strings.TrimSpace(settings[i].CredentialRef) == "" {
				settings[i].CredentialRef = ref
			}
		}
	}
	return settings, nil
}

func isDefaultOpenAICompatibleProvider(p codebox.InferenceProvider) bool {
	return p.InstanceID() == string(codebox.ProviderOpenAICompatible) &&
		p.Kind == codebox.ProviderOpenAICompatible &&
		p.BaseURL == codebox.DefaultOpenAICompatibleBaseURL &&
		p.Name == codebox.DefaultOpenAICompatibleName
}

func hasDefaultOpenAICompatibleProvider(providers []codebox.InferenceProvider) bool {
	for _, p := range providers {
		if isDefaultOpenAICompatibleProvider(p) {
			return true
		}
	}
	return false
}

func sameStrings(a, b []string) bool {
	return slices.Equal(a, b)
}

// probeLocalModelServerFn is the launch-time probe seam for configured
// host-local model servers (Ollama, LM Studio, llama.cpp). Tests replace it so
// launch checks stay hermetic and never touch the host loopback.
var probeLocalModelServerFn = func(ctx context.Context, baseURL string) ([]string, error) {
	return codebox.ProbeLocalModelServer(ctx, nil, baseURL)
}

func localModelServerUnreachableMessage(p codebox.InferenceProvider) string {
	return fmt.Sprintf("le serveur de modèles local %s (%s) ne répond pas ; démarrez-le pour utiliser les modèles locaux ou retirez-le avec 'codebox init --advanced' ou 'codebox init --replace --local-server aucun --yes'", p.Name, p.BaseURL)
}

func warnIfLocalModelServerUnreachable(providers []codebox.InferenceProvider, launch *codebox.LaunchUX) {
	for _, p := range providers {
		if p.Kind != codebox.ProviderLocal {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := probeLocalModelServerFn(ctx, p.BaseURL)
		cancel()
		if err == nil {
			continue
		}
		msg := localModelServerUnreachableMessage(p)
		if launch != nil && launch.Terminal {
			launch.AddWarning("%s", msg)
		} else {
			fmt.Fprintf(os.Stderr, "Attention : %s\n", msg)
		}
	}
}

func reportLocalModelServerDoctor(w io.Writer, providers []codebox.InferenceProvider) {
	for _, p := range providers {
		if p.Kind != codebox.ProviderLocal {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		models, err := probeLocalModelServerFn(ctx, p.BaseURL)
		cancel()
		if err != nil {
			fmt.Fprintf(w, "Attention : %s\n", localModelServerUnreachableMessage(p))
			continue
		}
		fmt.Fprintf(w, "Serveur de modèles local : %s (%s) — joignable (%d modèle(s) ; port du poste %d)\n", p.Name, p.BaseURL, len(models), p.LocalPort)
	}
}

func projectManifestModels(projectRoot string) []string {
	if strings.TrimSpace(projectRoot) == "" {
		return nil
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectRoot))
	if err != nil {
		return nil
	}
	return manifest.Models
}

// resolveProviderOverlays turns the configured platforms into explicit
// provider blocks of the managed OpenCode config. The default OpenAI-compatible
// endpoint keeps its curated model definitions in ManagedOverlay.Models, while
// custom OpenAI-compatible endpoints (including multi-instance IDs), Mistral
// AI, and local servers are rendered as explicit ProviderOverlay entries.
func resolveProviderOverlays(providers []codebox.InferenceProvider, activeModels ...string) []codebox.ProviderOverlay {
	return resolveProviderOverlaysForProject("", providers, activeModels...)
}

func resolveProviderOverlaysForProject(projectRoot string, providers []codebox.InferenceProvider, activeModels ...string) []codebox.ProviderOverlay {
	var us codebox.UserSettings
	if path, err := codebox.UserSettingsPath(); err == nil {
		if read, readErr := codebox.ReadUserSettings(codebox.DefaultFS, path); readErr == nil {
			us = read
		}
	}
	projectModels := projectManifestModels(projectRoot)
	hasProjectModels := len(projectModels) > 0
	var out []codebox.ProviderOverlay
	for _, provider := range providers {
		if isDefaultOpenAICompatibleProvider(provider) {
			continue
		}
		instID := provider.InstanceID()
		var ids []string
		if hasProjectModels {
			ids = codebox.ProviderInstanceModelIDs(projectModels, instID, provider.Kind)
		} else {
			ids = codebox.ProviderInstanceModelIDs(us.Models, instID, provider.Kind)
		}
		for _, activeModel := range activeModels {
			if activeModel == "" {
				continue
			}
			var activeID string
			if prefix, rest, ok := strings.Cut(activeModel, "/"); ok && prefix == instID && rest != "" {
				activeID = rest
			} else if !strings.Contains(activeModel, "/") && instID == string(codebox.ProviderOpenAICompatible) {
				activeID = activeModel
			}
			if activeID != "" && !containsString(ids, activeID) {
				ids = append(ids, activeID)
			}
		}
		if len(ids) == 0 && !hasProjectModels && len(us.Models) == 0 && provider.Kind == codebox.ProviderLocal {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			probed, err := probeLocalModelServerFn(ctx, provider.BaseURL)
			cancel()
			if err == nil {
				ids = append(ids, probed...)
			}
		}
		if len(ids) == 0 {
			continue
		}
		models := make([]codebox.ProviderModelConfig, 0, len(ids))
		for _, id := range ids {
			ref := instID + "/" + id
			config := codebox.ProviderModelConfig{ID: id, Name: id}
			if apiID := us.ProviderModelIDs[ref]; apiID != "" {
				config.ModelID = apiID
			} else if instID == string(provider.Kind) {
				if apiID := us.ProviderModelIDs[string(provider.Kind)+"/"+id]; apiID != "" {
					config.ModelID = apiID
				}
			}
			models = append(models, config)
		}
		baseURL := provider.BaseURL
		if provider.Kind == codebox.ProviderLocal {
			baseURL = codebox.LocalGuestBaseURL(provider.LocalPort)
		}
		out = append(out, codebox.ProviderOverlay{
			Kind:      instID,
			Name:      provider.Name,
			BaseURL:   baseURL,
			APIKeyEnv: provider.APIKeyEnv,
			NoKey:     provider.NoKey,
			Models:    models,
		})
	}
	return out
}

func canonicalOpenAICompatibleModelRef(model string) string {
	prefix := string(codebox.ProviderOpenAICompatible) + "/"
	for _, choice := range codebox.DefaultOpenAICompatibleModels() {
		if model == prefix+choice.ID || model == choice.ID || model == choice.OpenCodeID || model == choice.Ref() {
			return choice.Ref()
		}
	}
	return model
}

func canonicalOpenAICompatibleModelID(id string) string {
	prefix := string(codebox.ProviderOpenAICompatible) + "/"
	for _, choice := range codebox.DefaultOpenAICompatibleModels() {
		if id == choice.ID || id == choice.OpenCodeID || id == choice.Ref() || id == prefix+choice.ID {
			return choice.ID
		}
	}
	return id
}

func resolveEnabledOpenAICompatibleModels(activeModels ...string) []codebox.OpenAICompatibleModelConfig {
	return resolveEnabledOpenAICompatibleModelsForProject("", activeModels...)
}

func resolveEnabledOpenAICompatibleModelsForProject(projectRoot string, activeModels ...string) []codebox.OpenAICompatibleModelConfig {
	for i, activeModel := range activeModels {
		activeModels[i] = canonicalOpenAICompatibleModelRef(activeModel)
	}
	var ids []string
	addID := func(raw string) {
		id := canonicalOpenAICompatibleModelID(raw)
		if id != "" && !containsString(ids, id) {
			ids = append(ids, id)
		}
	}
	projectModels := projectManifestModels(projectRoot)
	hasProjectModels := len(projectModels) > 0
	if hasProjectModels {
		for _, ref := range codebox.ProviderInstanceModelIDs(projectModels, string(codebox.ProviderOpenAICompatible), codebox.ProviderOpenAICompatible) {
			addID(ref)
		}
	} else {
		var hasUserModels bool
		if path, err := codebox.UserSettingsPath(); err == nil {
			if settings, readErr := codebox.ReadUserSettings(codebox.DefaultFS, path); readErr == nil && len(settings.Models) > 0 {
				hasUserModels = true
				for _, ref := range codebox.ProviderInstanceModelIDs(settings.Models, string(codebox.ProviderOpenAICompatible), codebox.ProviderOpenAICompatible) {
					addID(ref)
				}
			}
		}
		if !hasUserModels && len(ids) == 0 {
			// Expose all curated default OpenAI-compatible models by default so
			// OpenCode's /models selector is not stuck on two entries (#506).
			for _, choice := range codebox.DefaultOpenAICompatibleModels() {
				addID(choice.ID)
			}
		}
	}
	var configured []codebox.OpenAICompatibleModelConfig
	choices := codebox.DefaultOpenAICompatibleModels()
	for _, id := range ids {
		found := false
		for _, choice := range choices {
			if id == choice.ID {
				configured = append(configured, choice.ModelConfig())
				found = true
				break
			}
		}
		if !found {
			configured = append(configured, codebox.OpenAICompatibleModelConfig{ID: id, Name: id})
		}
	}
	prefix := string(codebox.ProviderOpenAICompatible) + "/"
	for _, activeModel := range activeModels {
		if !strings.HasPrefix(activeModel, prefix) {
			continue
		}
		activeID := strings.TrimPrefix(activeModel, prefix)
		activeConfigured := false
		for _, choice := range choices {
			if choice.Ref() == activeModel || prefix+choice.ID == activeModel || activeID == choice.ID || activeID == choice.OpenCodeID {
				activeConfigured = containsString(ids, choice.ID)
				if !activeConfigured {
					configured = append(configured, choice.ModelConfig())
				}
				break
			}
		}
		for _, model := range configured {
			if model.ID == activeID {
				activeConfigured = true
			}
		}
		if !activeConfigured {
			configured = append(configured, codebox.OpenAICompatibleModelConfig{ID: activeID, Name: activeID})
		}
	}
	return configured
}

// opencodeConfigReview surfaces managed-field conflicts between the overlay
// and the project's OpenCode configuration (D-001: OpenCode ignores unknown
// keys and never exposes a merge diff, so codebox must detect them). The
// overlay still wins (final merge), so the message says so.
func opencodeConfigReview(projectRoot string, overlay codebox.ManagedOverlay) (string, error) {
	cfgPath := codebox.FindProjectOpenCodeConfig(projectRoot)
	if cfgPath == "" {
		return "", nil
	}
	project, err := codebox.ParseProjectOpenCodeConfig(projectRoot, cfgPath)
	if err != nil {
		return "", err
	}
	conflicts := codebox.DetectOverlayConflicts(project, overlay)
	return codebox.FormatConflicts(conflicts), nil
}

// requireTrustedExecutionInputs blocks the launch when the project carries
// execution-relevant inputs that are unapproved or changed since approval:
// OpenCode project plugins and MCP commands, and Pi project extensions and
// settings. Read-only commands (stop, check, status, logs, shell on an
// already-running guest) are not gated here; only paths that start a
// runtime.
func requireTrustedExecutionInputs(projectRoot string) error {
	unapproved, err := codebox.DiscoverUnapprovedInputs(codebox.DefaultFS, codebox.DefaultStateDir(), projectRoot)
	if err != nil {
		return err
	}
	if len(unapproved) == 0 {
		return nil
	}
	if launchTrustTTYFn() {
		return approveLaunchInputs(projectRoot, unapproved)
	}
	var lines []string
	for _, u := range unapproved {
		lines = append(lines, fmt.Sprintf("  %s (%s)", u.Path, u.Reason))
	}
	return fmt.Errorf("ce projet déclare des entrées qui exécutent du code ou lancent des processus (greffons OpenCode et commandes MCP, extensions et réglages Pi), et elles ne sont pas approuvées pour leur contenu actuel :\n%s\n"+
		"Relisez-les, puis lancez 'codebox trust approve' pour enregistrer l'approbation du contenu actuel",
		strings.Join(lines, "\n"))
}

// configCmd implements `codebox config <subcommand>`. It is read-only: it
// resolves and explains the effective configuration without mutating the
// environment or writing any file. `explain` shows each managed field with
// its winning source (flags > CODEBOX_* env > project > user > default),
// secrets never included.
func configCmd(parsed parsedArgs) (int, error) {
	inv, err := newInvocation(nil, parsed.credentialStore, false)
	if err != nil {
		return 2, err
	}
	return configCmdWithInvocation(inv, parsed)
}

func configCmdWithInvocation(inv InvocationContext, parsed parsedArgs) (int, error) {
	args := parsed.configArgs
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Usage : codebox config <explain|lang>")
		return 2, nil
	}
	switch args[0] {
	case "explain":
		return configExplainCmdWithInvocation(inv, parsed)
	case "lang":
		return configLangCmd(parsed)
	default:
		return 2, fmt.Errorf("Commande config inconnue : %s (attendu explain ou lang)", args[0])
	}
}

// configLangCmd inspects or updates the persisted user UI language in
// ~/.config/codebox/settings.json without touching any other settings.
func configLangCmd(parsed parsedArgs) (int, error) {
	args := parsed.configArgs[1:]
	if len(args) > 1 {
		return 2, fmt.Errorf("Usage : codebox config lang [en|fr|auto]")
	}
	settingsPath, err := core.UserSettingsPath()
	if err != nil {
		return 1, err
	}
	us, err := core.ReadUserSettings(settingsPath)
	if err != nil {
		return 1, err
	}
	if len(args) == 0 {
		resolved, err := resolveCLILocale(parsed.lang, us.Language, os.LookupEnv)
		if err != nil {
			return 2, err
		}
		fmt.Printf("%s (%s)\n", resolved.Code, resolved.Source)
		return 0, nil
	}

	raw := strings.TrimSpace(args[0])
	if strings.EqualFold(raw, i18n.AutoValue) {
		us.Language = ""
		if err := core.WriteUserSettings(settingsPath, us); err != nil {
			return 1, err
		}
		resolved, err := resolveCLILocale(parsed.lang, "", os.LookupEnv)
		if err != nil {
			return 2, err
		}
		i18n.SetLocale(resolved.Tag)
		fmt.Printf("langue : auto (%s, %s)\n", resolved.Code, resolved.Source)
		return 0, nil
	}

	tag, code, err := i18n.ParseSupported(raw)
	if err != nil {
		return 2, fmt.Errorf("langue non prise en charge %q (attendu : en, fr ou auto)", raw)
	}
	us.Language = code
	if err := core.WriteUserSettings(settingsPath, us); err != nil {
		return 1, err
	}
	i18n.SetLocale(tag)
	fmt.Printf("langue : %s\n", code)
	return 0, nil
}

// configExplainCmd resolves all plugin axes, plugin-owned config fields, and
// scalar settings through core.ConfigResolver and prints secret-free
// provenance (flags > CODEBOX_* env > project > user > defaults).
func configExplainCmd(parsed parsedArgs) (int, error) {
	inv, err := newInvocation(nil, parsed.credentialStore, false)
	if err != nil {
		return 2, err
	}
	return configExplainCmdWithInvocation(inv, parsed)
}

func configExplainCmdWithInvocation(inv InvocationContext, parsed parsedArgs) (int, error) {
	inv, err := inv.EnsureRegistry()
	if err != nil {
		return 1, err
	}
	resolver, err := core.NewConfigResolver(inv.Registry)
	if err != nil {
		return 1, err
	}
	settingsPath, err := core.UserSettingsPath()
	if err != nil {
		return 1, err
	}
	us, err := core.ReadUserSettings(settingsPath)
	if err != nil {
		return 1, err
	}
	projectRoot, _ := os.Getwd()
	if pc, derr := codebox.DiscoverProject("."); derr == nil && strings.TrimSpace(pc.Root) != "" {
		projectRoot = pc.Root
	}
	var pmPtr *core.ProjectManifest
	if pm, perr := core.ReadProjectManifest(core.ProjectManifestPath(projectRoot)); perr == nil {
		pmPtr = &pm
	} else if !os.IsNotExist(perr) {
		// A present-but-invalid manifest is a configuration problem, not an
		// absent one: report it rather than silently showing defaults.
		return 1, perr
	}
	resolved, err := resolver.Resolve(core.ResolveInput{
		Flags: core.FlagOverrides{
			Runtime:         parsed.runtime,
			Agent:           parsed.agent,
			CredentialStore: parsed.credentialStore,
			Isolation:       parsed.isolation,
			NetworkMode:     parsed.networkMode,
			Lang:            parsed.lang,
		},
		Env:     os.LookupEnv,
		User:    &us,
		Project: pmPtr,
	})
	if err != nil {
		return 1, err
	}
	fmt.Print(core.FormatExplain(resolved.Explain))
	return 0, nil
}

var launchProviderKeyCheckFn = codebox.CheckLaunchProviderKey

func attachCmd(
	d *core.Dispatcher,
	sealedHost *codebox.SealedGuestHost,
	cfg codebox.Config,
	runtimeID, instance, projectRoot string,
	launch *codebox.LaunchUX,
	overlay codebox.ManagedOverlay,
) (int, error) {
	ctx := context.Background()
	if cfg.Isolation != codebox.IsolationFull {
		if err := codebox.ValidateOpenCodeBackend(cfg); err != nil {
			return 0, err
		}
		help, err := codebox.OpenCodeHelp(ctx, "--help")
		if err != nil || !strings.Contains(help, "--server") {
			return 0, fmt.Errorf("OpenCode v2 est requis sur le poste ; installez-le avec 'npm install -g @opencode/cli@%s'", codebox.OpenCodeVersion)
		}
	}
	if err := d.Prepare(ctx, runtimeID); err != nil {
		return 0, err
	}
	if strings.TrimSpace(cfg.WorkspaceDir) != "" {
		if err := os.MkdirAll(cfg.WorkspaceDir, 0o755); err != nil {
			return 0, err
		}
	}
	if sealedHost != nil {
		sealedHost.NoteWorkspaceHygiene(ctx)
	}
	// Reconcile when the runtime supports it (P07): an existing instance
	// gets its configuration classified and an interrupted apply resumed,
	// instead of a blind start. This must run before rejecting a revoked
	// provider key so any pending secret-approval revocation on an existing
	// sandbox is still applied (#520).
	inst, err := startWithLaunchReport(ctx, d, runtimeID, cfg, launch, overlay)
	if err != nil {
		var recreateErr *plugins.ErrRecreateNeeded
		if sealedHost != nil && errors.As(err, &recreateErr) && attachIsTTYFn() {
			if code, rerr := handleInteractiveRecreateOnLaunch(ctx, d, sealedHost, cfg, runtimeID, instance, projectRoot, launch, overlay, recreateErr); rerr != nil {
				return code, rerr
			}
			inst, _ = d.Instance(runtimeID)
		} else {
			return 0, err
		}
	}
	if err := launchProviderKeyCheckFn(ctx, cfg, overlay.EffectiveOverlay().Model); err != nil {
		return 1, err
	}
	if sealedHost != nil && inst != nil {
		if diag := sealedHost.CheckGuestDNS(ctx, inst); diag != nil {
			return 1, diag
		}
	}
	if cfg.Isolation == codebox.IsolationFull {
		// The whole agent lives in the guest: no host opencode preflight, no
		// health endpoint, no attach. The host is only a terminal passthrough.
		printLaunchReport(launch)
		agentErr := d.LaunchInteractive(ctx, runtimeID)
		code := exitCodeOf(agentErr)
		exitScreen(ctx, d, sealedHost, cfg, runtimeID, instance, launch)
		return code, agentErr
	}
	endpoint, err := d.Endpoint(ctx, runtimeID)
	if err != nil {
		return 0, err
	}
	// A typo in CODEBOX_START_TIMEOUT must not block commands that never start
	// a runtime, so it is validated only here, where it is actually read.
	if cfg.StartTimeoutErr != nil {
		return 0, cfg.StartTimeoutErr
	}
	// Fail before starting a runtime rather than after, when the TUI cannot open.
	if _, err := exec.LookPath("opencode"); err != nil {
		return 0, fmt.Errorf("la CLI 'opencode' est requise pour attacher l'interface mais est introuvable dans le PATH ; installez-la avec 'npm install -g @opencode/cli@%s'", codebox.OpenCodeVersion)
	}
	// Microsandbox's launch report has already waited before saving its timing.
	if launch == nil {
		fmt.Fprintln(os.Stderr, "Préparation de l'agent…")
		health := codebox.DefaultHealthConfig()
		health.Deadline = cfg.StartTimeout
		health.Progress = os.Stderr
		if err := codebox.WaitHealthy(ctx, endpoint, cfg.Username, cfg.Password, health, nil); err != nil {
			return 0, fmt.Errorf("%w\n  Lancez 'codebox logs --runtime %s' pour voir la cause, ou 'codebox restart --runtime %s' pour la recréer.", err, runtimeID, runtimeID)
		}
	}

	hasSessions, sessionErr := codebox.OpenCodeRemoteHasSessions(ctx, endpoint, cfg.Username, cfg.Password)
	var help string
	var helpErr error
	if sessionErr == nil && hasSessions {
		help, helpErr = codebox.OpenCodeHelp(ctx, "--help")
	}
	resumeArgs, warn := codebox.OpenCodeResumeArgs(hasSessions, sessionErr, help, helpErr)
	if warn {
		if launch != nil && launch.Terminal {
			launch.AddWarning("reprise automatique indisponible ; les sessions restent accessibles dans OpenCode")
		} else {
			codebox.WarnOpenCodeResumeUnavailable("sur le poste")
		}
	}
	printLaunchReport(launch)
	attachErr := codebox.RunInteractiveEnv(codebox.OpenCodeClientEnv(cfg.Password), "opencode", openCodeAttachArgs(endpoint, resumeArgs)...)
	code := exitCodeOf(attachErr)
	exitScreen(ctx, d, sealedHost, cfg, runtimeID, instance, launch)
	return code, attachErr
}

// openCodeAttachArgs keeps the host-TUI backend path consistent with the
// guest TUI paths: resume the latest conversation, while leaving /new
// available inside OpenCode to start a fresh one.
func openCodeAttachArgs(endpoint string, resumeArgs []string) []string {
	args := []string{"--server", endpoint}
	return append(args, resumeArgs...)
}

func lifecycleCmd(
	d *core.Dispatcher,
	sealedHost *codebox.SealedGuestHost,
	cfg codebox.Config,
	runtimeID, action string,
	launch *codebox.LaunchUX,
	overlay codebox.ManagedOverlay,
) (int, error) {
	ctx := context.Background()

	// start, restart and recreate all refuse to run while another
	// runtime's instance is active. recreate displaces the selected
	// runtime's own instance, not another runtime's: leaving Prepare out
	// would start a second environment while the first is still up,
	// violating the one-active-instance policy.
	if action == "start" || action == "restart" {
		if err := d.Prepare(ctx, runtimeID); err != nil {
			return 0, err
		}
	} else if action == "recreate" {
		if err := d.PrepareForRecreate(ctx, runtimeID); err != nil {
			return 0, err
		}
	}
	if strings.TrimSpace(cfg.WorkspaceDir) != "" {
		if err := os.MkdirAll(cfg.WorkspaceDir, 0o755); err != nil {
			return 0, err
		}
	}
	if sealedHost != nil {
		sealedHost.NoteWorkspaceHygiene(ctx)
	}

	var inst plugins.RuntimeInstance
	var err error
	switch action {
	case "start":
		inst, err = startWithLaunchReport(ctx, d, runtimeID, cfg, launch, overlay)
	case "restart":
		// restart is non-destructive (P07): it stops and starts the existing
		// instance, preserving disk and guest state.
		inst, err = d.Restart(ctx, runtimeID)
	case "recreate":
		// recreate is the explicit destructive rebuild. The destruction is
		// named and confirmed; on a non-TTY (CI, scripts) it refuses rather
		// than destroying silently.
		if code, cerr := confirmRecreateFn(codebox.Runtime(runtimeID)); cerr != nil {
			return code, cerr
		}
		inst, err = d.Recreate(ctx, runtimeID)
		if err == nil && sealedHost != nil {
			err = sealedHost.ClearApplyRecord()
		}
	default:
		err = fmt.Errorf("action non prise en charge %q", action)
	}
	if err == nil && (action == "restart" || action == "recreate") {
		err = waitLaunchReadyCore(ctx, cfg, launch, inst)
	}
	if err == nil && (action == "start" || action == "restart" || action == "recreate") {
		if action != "start" {
			recordLaunchDetails(launch, cfg, overlay)
		}
		printLaunchReport(launch)
	}
	if err == nil && action == "recreate" {
		fmt.Println("Lancez 'codebox' pour démarrer l'agent.")
	}
	return 0, err
}

// attachIsTTYFn gates interactive launch-time recreate recovery so tests can
// drive both TTY and non-TTY branches without a real terminal.
var attachIsTTYFn = isTTY

// confirmStopConflictFn asks whether to stop conflicting running instances
// before launching the current project (#562). Uses Huh in interactive
// terminals and falls back to a plain-text prompt when --no-color is set.
var confirmStopConflictFn = func(title, description string) (bool, error) {
	if wizardHuhFn() {
		return huhConfirm(title, description, false)
	}
	fmt.Fprintln(os.Stderr, description)
	fmt.Fprintf(os.Stderr, "%s (o/N) ", title)
	reply, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(reply)) {
	case "o", "oui", "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}

// confirmLaunchRecreateFn asks one yes/no confirmation before recreating a
// sandbox during `codebox` launch (#507). Tests replace this seam.
var confirmLaunchRecreateFn = func(reason string) (bool, error) {
	desc := "Cause : " + reason + "\n" +
		"La recréation supprime les sessions de l'agent, les outils installés dans la sandbox et les fichiers non appliqués dans votre dossier, puis relance l'agent automatiquement."
	if wizardHuhFn() {
		return huhConfirm("Recréer la sandbox maintenant ?", desc, false)
	}
	fmt.Fprintln(os.Stderr, desc)
	fmt.Fprint(os.Stderr, "Recréer la sandbox et démarrer l'agent ? (o/N) ")
	reply, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(reply)) {
	case "o", "oui", "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}

// launchRecreateBackupPath returns a unique per-attempt patch path in host
// state so repeated recreations never overwrite an earlier unapplied backup
// (#507).
func launchRecreateBackupPath(stateDir, instance string) string {
	stamp := launchNowFn().UTC().Format("20060102-150405.000000000")
	return filepath.Join(codebox.InstanceStateDir(stateDir, instance), fmt.Sprintf("recreate-backup-%s.patch", stamp))
}

// launchRecreateRecoverFn and launchRecreateRunFn are test seams so cmd/codebox
// unit tests can exercise handleInteractiveRecreateOnLaunch without touching a
// real Microsandbox SDK client or host state (#507).
var launchRecreateRecoverFn = func(ctx context.Context, d *core.Dispatcher, host *codebox.SealedGuestHost, cfg codebox.Config, runtimeID, instance string) {
	inst, err := d.Recover(ctx, runtimeID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Sauvegarde automatique impossible avant recréation : %v\n", err)
		return
	}
	host.BindInstance(inst)
	if status, serr := host.GuestBranchStatus(ctx); serr == nil {
		if line := guestBranchLine(status); line != "" {
			fmt.Fprintln(os.Stderr, line)
		}
	}
	if warning, werr := host.GuestRecoveryWarning(ctx); werr == nil && warning != "" {
		fmt.Fprintln(os.Stderr, warning)
	}
	unrecovered, uerr := host.UnrecoveredGuestChanges(ctx)
	if uerr != nil {
		fmt.Fprintf(os.Stderr, "Impossible de vérifier les modifications de la sandbox : %v\n", uerr)
		return
	}
	if len(unrecovered) == 0 {
		fmt.Fprintln(os.Stderr, "Aucune modification non récupérée dans la sandbox.")
		return
	}
	backupTarget := launchRecreateBackupPath(codebox.DefaultStateDir(), instance)
	if patchPath, perr := host.BackupGuestChangesForRecreate(ctx, cfg.WorkspaceDir, unrecovered, backupTarget); perr != nil {
		fmt.Fprintf(os.Stderr, "Sauvegarde automatique du patch impossible : %v\n", perr)
	} else if patchPath != "" {
		fmt.Fprintf(os.Stderr, "Sauvegarde automatique enregistrée : %s\n", patchPath)
	}
	if _, aerr := runWorkspaceApply(host, cfg.WorkspaceDir, instance, false); aerr != nil {
		fmt.Fprintf(os.Stderr, "La récupération dans votre dossier a échoué : %v (le patch de sauvegarde reste disponible).\n", aerr)
	}
}

var launchRecreateRunFn = func(ctx context.Context, d *core.Dispatcher, runtimeID string) (plugins.RuntimeInstance, error) {
	return d.Recreate(ctx, runtimeID)
}

// handleInteractiveRecreateOnLaunch explains the exact creation-fixed change,
// saves any unrecovered sealed-workspace work to a unique host-state patch
// (and offers reviewed workspace apply), revalidates execution-input trust in
// case recovery wrote or changed plugins/extensions/MCP commands, asks one
// yes/no confirmation, and recreates the sandbox so attachCmd can launch the
// agent directly (#507).
func handleInteractiveRecreateOnLaunch(
	ctx context.Context,
	d *core.Dispatcher,
	sealedHost *codebox.SealedGuestHost,
	cfg codebox.Config,
	runtimeID, instance, projectRoot string,
	launch *codebox.LaunchUX,
	overlay codebox.ManagedOverlay,
	recreateErr *plugins.ErrRecreateNeeded,
) (int, error) {
	fmt.Fprintf(os.Stderr, "\nLa sandbox (%s) doit être recréée : %s.\n", recreateErr.Instance, recreateErr.Reason)

	// Automatically inspect and back up sealed-workspace work before asking
	// for recreate confirmation. Never write directly into the host checkout
	// without review: automatic backup writes a 0600 patch to a unique path in
	// host state, and applying into the checkout goes through the existing
	// reviewed apply flow.
	launchRecreateRecoverFn(ctx, d, sealedHost, cfg, runtimeID, instance)

	// Recovery may have applied new or modified execution inputs (.opencode
	// plugins, opencode.json MCP commands, .pi extensions/settings) into the
	// host checkout after the initial launch trust check ran. Re-run the trust
	// gate before confirming recreation or launching the agent.
	trustRoots := []string{}
	if root := strings.TrimSpace(projectRoot); root != "" {
		trustRoots = append(trustRoots, filepath.Clean(root))
	}
	if ws := strings.TrimSpace(cfg.WorkspaceDir); ws != "" {
		cleanWS := filepath.Clean(ws)
		if len(trustRoots) == 0 || trustRoots[0] != cleanWS {
			trustRoots = append(trustRoots, cleanWS)
		}
	}
	for _, root := range trustRoots {
		if err := requireTrustedExecutionInputs(root); err != nil {
			return 1, err
		}
	}

	confirmed, err := confirmLaunchRecreateFn(recreateErr.Reason)
	if err != nil {
		return 1, err
	}
	if !confirmed {
		return 1, fmt.Errorf("recréation annulée ; rien n'a été détruit")
	}
	if err := d.PrepareForRecreate(ctx, runtimeID); err != nil {
		return 1, err
	}
	begun := launchNowFn()
	inst, err := launchRecreateRunFn(ctx, d, runtimeID)
	if err != nil {
		return 1, err
	}
	if sealedHost != nil {
		if err := sealedHost.ClearApplyRecord(); err != nil {
			return 1, err
		}
	}
	if err := waitLaunchReadyCore(ctx, cfg, launch, inst); err != nil {
		return 1, err
	}
	if launch != nil {
		launch.Observe(launchNowFn().Sub(begun))
		recordLaunchDetails(launch, cfg, overlay)
	}
	printLaunchReport(launch)
	return 0, nil
}

var launchNowFn = time.Now

func recordLaunchDetails(launch *codebox.LaunchUX, cfg codebox.Config, overlay codebox.ManagedOverlay) {
	if launch == nil {
		return
	}
	var names []string
	for _, skill := range cfg.ProjectSkills {
		names = append(names, skill.ID)
	}
	launch.RecordSkills(names)
	launch.RecordMCP(overlay.MCPConnectors)
}

func startWithLaunchReport(
	ctx context.Context,
	d *core.Dispatcher,
	runtimeID string,
	cfg codebox.Config,
	launch *codebox.LaunchUX,
	overlay codebox.ManagedOverlay,
) (plugins.RuntimeInstance, error) {
	if launch != nil && launch.Terminal {
		fmt.Fprintf(os.Stderr, "Démarrage de la sandbox pour %s…\n", launch.ProjectName)
	}
	begun := launchNowFn()
	inst, err := d.StartOrReconcile(ctx, runtimeID)
	if err != nil {
		return nil, err
	}
	if err := waitLaunchReadyCore(ctx, cfg, launch, inst); err != nil {
		return nil, err
	}
	if launch != nil {
		launch.Observe(launchNowFn().Sub(begun))
		recordLaunchDetails(launch, cfg, overlay)
	}
	return inst, nil
}

func printLaunchReport(launch *codebox.LaunchUX) {
	if launch == nil || !launch.Terminal {
		return
	}
	for _, line := range launch.Checklist() {
		fmt.Fprintln(os.Stderr, line)
	}
}

var confirmRecreateFn = confirmDestructiveRecreate

// confirmDestructiveRecreate asks the user to confirm what recreate destroys.
// On a non-TTY (CI, scripts) it refuses rather than destroying silently: the
// explicit replacement is `codebox clean --runtime <runtime>` followed by start,
// which names the instance and the loss in its own output.
func confirmDestructiveRecreate(rt codebox.Runtime) (int, error) {
	fmt.Fprintf(os.Stderr, "Attention : recreate --runtime %s reconstruit de zéro l'environnement %s et DÉTRUIT : les sessions de la sandbox, les outils installés dans la sandbox et les fichiers propres à la sandbox.\n", rt, rt)
	if rt == codebox.RuntimeMicrosandbox {
		fmt.Fprintln(os.Stderr, "Pour récupérer d'abord le travail de l'agent : 'codebox workspace recover' puis 'codebox workspace apply'.")
	}
	if !isTTY() {
		return 1, fmt.Errorf("recreate est destructeur et exige une confirmation interactive ; lancez 'codebox clean --runtime %s' puis 'codebox start --runtime %s' si vous voulez vraiment recréer", rt, rt)
	}
	if wizardHuhFn() {
		confirmed, err := huhConfirm(fmt.Sprintf("Recréer la sandbox (%s) ?", rt), "Les sessions, outils installés et fichiers propres à la sandbox seront supprimés.", false)
		if err != nil {
			return 1, err
		}
		if !confirmed {
			return 1, fmt.Errorf("non confirmé ; rien n'a été détruit")
		}
		return 0, nil
	}
	fmt.Printf("Recréer %s et perdre cet état ? (o/N) ", rt)
	reply, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	trimmed := strings.ToLower(strings.TrimSpace(reply))
	if trimmed != "o" && trimmed != "oui" && trimmed != "y" && trimmed != "yes" && trimmed != strings.ToLower(string(rt)) {
		return 1, fmt.Errorf("non confirmé ; rien n'a été détruit")
	}
	return 0, nil
}

// isTTY reports whether stdin can actually carry an interactive answer.
//
// A character device is not sufficient: /dev/null is one, and
// `something < /dev/null` is exactly how a script says "never wait on input".
// Reporting it as a terminal made the non-interactive paths take the
// interactive branch, which ranges from a confusing failure to silently
// accepting a default the caller meant to be asked about.
func isTTY() bool {
	return isTTYFile(os.Stdin)
}

func isTTYFile(file *os.File) bool {
	info, err := file.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	if devNull, err := os.Open(os.DevNull); err == nil {
		defer func() { _ = devNull.Close() }()
		if nullInfo, err := devNull.Stat(); err == nil && os.SameFile(info, nullInfo) {
			return false
		}
	}
	return true
}

func exitCodeOf(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return 1
}

func usage() {
	fmt.Println(`codebox — gérer la sandbox de codage isolée

Usage :
  codebox [commande] [--runtime <id>] [--agent <id>] [--credential-store <id>] [--isolation backend | full] [--network strict | registries | open] [--lang <en|fr>]

Lancez codebox sans commande pour démarrer le runtime sélectionné. Sur un
poste non configuré, la valeur par défaut est Microsandbox/full avec OpenCode :
l'agent et l'interface tournent dans la sandbox. L'isolation backend est une
option explicite qui exécute le backend dans la sandbox et attache l'interface
du poste.

Commandes :
  start      Démarrer un backend sans attacher l'interface
  acp        Exposer l'agent de la sandbox via Agent Client Protocol (Microsandbox/full)
  stop       Arrêter l'instance du projet courant (stop --all pour toutes les
             instances codebox)
  check      Vérifier le backend actif et la plateforme d'inférence
  restart    Arrêter puis démarrer l'instance du projet courant (non destructif)
  recreate   Reconstruire de zéro la sandbox sélectionnée (destructif ;
             demande confirmation)
  logs       Afficher les journaux du runtime sélectionné et quitter
             (logs --follow pour les suivre)
  shell      Ouvrir un shell dans le runtime sélectionné
  clean      Supprimer la sandbox sélectionnée et son état local
  doctor     Vérifier l'installation du runtime sélectionné
  config     Afficher la configuration gérée ou régler la langue (explain, lang)
  auth       Gérer les identifiants globaux (add, status, remove)
  bindings   Approuver ou révoquer les liaisons d'identifiants optionnelles de
             ce projet (list, approve, revoke)
  trust      Approuver les entrées de projet liées à l'exécution (status,
             approve)
  mcp        Vérifier les endpoints MCP distants configurés (status)
  ports      Gérer les ports de preview publiés à la demande (list, add, remove)
  init       Configurer ce projet : mode de partage, modèle, ressources de la
             sandbox, MCP distants et référence d'identifiant.
             Interactif par défaut ; voir 'codebox init --help' pour les options.
  workspace  Gérer le workspace de la sandbox : ce qui
             franchit la frontière, les ré-inclusions par fichier, le
             rafraîchissement et l'export relu (status, sync, allow, deny,
             export). Le dossier du projet sur le poste n'est jamais monté.
  setup      Configurer le poste : prérequis, identifiants, identité, modèle,
             puis installer le runtime géré (setup doctor pour le diagnostic
             en lecture seule)
  stats      Gérer le partage optionnel de statistiques d'usage (on, off, show)
  plugins    Afficher les plugins compilés, leurs capacités et les défauts
  update     Relire et appliquer les mises à jour de skills pinnées du projet
  version    Afficher l'identité de compilation
  help       Afficher cette aide

Sélection des plugins (runtime, agent, trousseau) :
  Lancez 'codebox plugins' pour lister les plugins compilés et leurs capacités.
  Microsandbox en isolation full est la valeur par défaut : l'agent tourne dans
  la microVM et son workspace est isolé (aucun fichier du poste n'est monté).
  Passez --runtime <id> (ou CODEBOX_RUNTIME), --agent <id> (ou CODEBOX_AGENT)
  et --credential-store <id> (ou CODEBOX_CREDENTIAL_STORE) pour remplacer les
  défauts ; un flag explicite l'emporte toujours. agent-vm monte le dossier,
  transmet l'identifiant à la sandbox en clair et exige
  --acknowledge-guest-credentials pour démarrer.

  Un .env du dossier de travail n'est pas chargé implicitement ; les variables
  exportées le sont toujours. La clé d'API se stocke dans le trousseau avec
  'codebox setup' ou 'codebox auth add openai-compatible'.

Isolation :
  --isolation full (défaut) : tout l'agent, interface comprise, tourne dans la
  sandbox ; le poste n'est qu'un terminal de passage.
  --isolation backend : l'agent tourne comme serveur dans la sandbox et
  l'interface s'y attache depuis le poste. CODEBOX_ISOLATION est utilisée quand
  aucun flag n'est fourni ; le flag l'emporte toujours. La façon dont chaque
  runtime gère l'identifiant dans chaque mode est décrite ci-dessus.`)
}

type runtimePluginResourceConfig struct {
	CPUs         int                    `json:"cpus"`
	MemoryMB     int                    `json:"memoryMB"`
	Ports        *[]codebox.PortMapping `json:"ports"`
	GuestImage   string                 `json:"guestImage"`
	BrowserImage string                 `json:"browserImage"`
	// agent-vm fields
	Template string `json:"template"`
	VM       string `json:"vm"`
	Image    string `json:"image"`
	MemoryGB int    `json:"memoryGB"`
	DiskGB   int    `json:"diskGB"`
}

func envIsSetNonEmpty(name string) bool {
	v, ok := os.LookupEnv(name)
	return ok && strings.TrimSpace(v) != ""
}

func userDefaultRuntimeConfig(effectiveRuntime codebox.Runtime) (runtimePluginResourceConfig, bool, error) {
	us, ok := currentUserSettings()
	if !ok {
		return runtimePluginResourceConfig{}, false, nil
	}
	if strings.TrimSpace(us.DefaultRuntime) != "" && strings.TrimSpace(us.DefaultRuntime) != string(effectiveRuntime) {
		return runtimePluginResourceConfig{}, false, nil
	}
	raw := strings.TrimSpace(string(us.DefaultRuntimeConfig))
	if raw == "" || raw == "null" {
		return runtimePluginResourceConfig{}, false, nil
	}
	var rc runtimePluginResourceConfig
	if err := json.Unmarshal([]byte(raw), &rc); err != nil {
		return runtimePluginResourceConfig{}, false, fmt.Errorf("configuration defaults.runtime.config invalide : %w", err)
	}
	return rc, true, nil
}

// applyRuntimePluginConfigLayer merges a user-level or project-level
// runtime.config block into cfg without overriding explicit environment
// variables. Security-sensitive host fields (guestImage, browserImage,
// agent-vm template/image/vm) are accepted only from host-owned user settings
// (allowHostOwned=true), never from a repository-controlled project manifest.
// Network egress mode remains strictly transient (--network / CODEBOX_NETWORK).
func applyRuntimePluginConfigLayer(cfg codebox.Config, effectiveRuntime codebox.Runtime, rc runtimePluginResourceConfig, sourceLabel string, allowHostOwned bool) (codebox.Config, error) {
	switch effectiveRuntime {
	case codebox.RuntimeAgentVM:
		if allowHostOwned {
			if !envIsSetNonEmpty("AGENT_VM_TEMPLATE") && strings.TrimSpace(rc.Template) != "" {
				cfg.AgentVMTemplate = strings.TrimSpace(rc.Template)
			}
			if !envIsSetNonEmpty("AGENT_VM_VM") && strings.TrimSpace(rc.VM) != "" {
				cfg.AgentVMVM = strings.TrimSpace(rc.VM)
			}
			if !envIsSetNonEmpty("AGENT_VM_IMAGE") && strings.TrimSpace(rc.Image) != "" {
				cfg.AgentVMImage = strings.TrimSpace(rc.Image)
			}
		}
		if !envIsSetNonEmpty("AGENT_VM_CPUS") && rc.CPUs != 0 {
			if rc.CPUs < 0 || rc.CPUs > codebox.MaxSandboxCPUs {
				return cfg, fmt.Errorf("%s demandent %d processeurs ; le runtime agent-vm accepte 1 à %d", sourceLabel, rc.CPUs, codebox.MaxSandboxCPUs)
			}
			cfg.AgentVMCPUs = rc.CPUs
		}
		if !envIsSetNonEmpty("AGENT_VM_MEMORY_GB") && rc.MemoryGB != 0 {
			if rc.MemoryGB < 0 {
				return cfg, fmt.Errorf("%s demandent une mémoire négative (%d Go)", sourceLabel, rc.MemoryGB)
			}
			cfg.AgentVMMemoryGB = rc.MemoryGB
		}
		if !envIsSetNonEmpty("AGENT_VM_DISK_GB") && rc.DiskGB != 0 {
			if rc.DiskGB < 0 {
				return cfg, fmt.Errorf("%s demandent un disque négatif (%d Go)", sourceLabel, rc.DiskGB)
			}
			cfg.AgentVMDiskGB = rc.DiskGB
		}
		return cfg, nil
	default:
		if rc.Ports != nil {
			if err := codebox.ValidatePortMappings(*rc.Ports); err != nil {
				return cfg, fmt.Errorf("correspondance de ports (%s) invalide : %w", sourceLabel, err)
			}
			if len(*rc.Ports) == 0 {
				cfg.Ports = nil
			} else {
				cfg.Ports = append([]codebox.PortMapping(nil), (*rc.Ports)...)
			}
			cfg.PortsConfigured = true
		}
		if !envIsSetNonEmpty("CODEBOX_CPUS") && rc.CPUs != 0 {
			if rc.CPUs < 0 || rc.CPUs > codebox.MaxSandboxCPUs {
				return cfg, fmt.Errorf("%s demandent %d processeurs ; le runtime de la sandbox accepte 1 à %d", sourceLabel, rc.CPUs, codebox.MaxSandboxCPUs)
			}
			cfg.CPUs = rc.CPUs
		}
		if !envIsSetNonEmpty("CODEBOX_MEMORY_MB") && rc.MemoryMB != 0 {
			if rc.MemoryMB < 0 || rc.MemoryMB > codebox.MaxSandboxMemoryMB {
				return cfg, fmt.Errorf("%s demandent %d MiB ; le runtime de la sandbox accepte 1 à %d", sourceLabel, rc.MemoryMB, codebox.MaxSandboxMemoryMB)
			}
			cfg.MemoryMB = rc.MemoryMB
		}
		if allowHostOwned {
			if !envIsSetNonEmpty("CODEBOX_GUEST_IMAGE") && strings.TrimSpace(rc.GuestImage) != "" {
				img := strings.TrimSpace(rc.GuestImage)
				if !strings.Contains(img, "@sha256:") {
					return cfg, fmt.Errorf("image invitée utilisateur %q non épinglée : une empreinte @sha256: est requise", img)
				}
				cfg.GuestImage = img
			}
			if !envIsSetNonEmpty("CODEBOX_BROWSER_IMAGE") && strings.TrimSpace(rc.BrowserImage) != "" {
				img := strings.TrimSpace(rc.BrowserImage)
				if !strings.Contains(img, "@sha256:") {
					return cfg, fmt.Errorf("image navigateur utilisateur %q non épinglée : une empreinte @sha256: est requise", img)
				}
				cfg.BrowserImage = img
			}
		}
		return cfg, nil
	}
}

// applyProjectSandboxResources applies the user defaults.runtime.config and
// project manifest's guest sizing and ports.
//
// Precedence follows the configuration contract: flag > exported CODEBOX_*
// variable > project manifest > user defaults.runtime.config > built-in default.
func applyProjectSandboxResources(cfg codebox.Config, projectRoot string) (codebox.Config, error) {
	return applySandboxResourcesForRuntime(cfg, codebox.RuntimeMicrosandbox, projectRoot)
}

func applySandboxResourcesForRuntime(cfg codebox.Config, effectiveRuntime codebox.Runtime, projectRoot string) (codebox.Config, error) {
	if userRC, hasUserRC, err := userDefaultRuntimeConfig(effectiveRuntime); err != nil {
		return cfg, err
	} else if hasUserRC {
		cfg, err = applyRuntimePluginConfigLayer(cfg, effectiveRuntime, userRC, "les réglages utilisateur", true)
		if err != nil {
			return cfg, err
		}
	}

	pm, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectRoot))
	if err != nil {
		// A missing manifest is the normal zero-flag state. A present but
		// unreadable one is reported by the paths that own that decision.
		return cfg, nil
	}
	// Apply project runtime.config plugin fields when the manifest targets this
	// runtime (or omits runtime ID, defaulting to microsandbox).
	if pm.Runtime == "" || pm.Runtime == string(effectiveRuntime) {
		raw := strings.TrimSpace(string(pm.RuntimeConfig))
		if raw != "" && raw != "null" {
			var projRC runtimePluginResourceConfig
			if uerr := json.Unmarshal([]byte(raw), &projRC); uerr != nil {
				return cfg, fmt.Errorf("configuration runtime.config du projet invalide : %w", uerr)
			}
			cfg, err = applyRuntimePluginConfigLayer(cfg, effectiveRuntime, projRC, "le manifeste du projet", false)
			if err != nil {
				return cfg, err
			}
		}
	}
	if pm.Ports != nil || pm.PortsConfigured {
		if len(pm.Ports) == 0 {
			cfg.Ports = nil
		} else {
			cfg.Ports = append([]codebox.PortMapping(nil), pm.Ports...)
		}
		cfg.PortsConfigured = true
	}
	if cfg.PortsConfigured {
		if err := codebox.ValidatePortMappings(cfg.Ports); err != nil {
			return cfg, fmt.Errorf("correspondance de ports du projet invalide : %w", err)
		}
	}
	// Zero means "not set in the manifest", which is the common case. Any
	// other out-of-range value — negative, or above what the runtime can
	// carry — is reported rather than ignored: a hand-edited manifest should
	// fail loudly on both sides of the range, not just above it.
	if effectiveRuntime != codebox.RuntimeAgentVM {
		if !envIsSetNonEmpty("CODEBOX_CPUS") {
			switch {
			case pm.CPUs == 0:
			case pm.CPUs < 0 || pm.CPUs > codebox.MaxSandboxCPUs:
				return cfg, fmt.Errorf("le manifeste du projet demande %d processeurs ; le runtime de la sandbox accepte 1 à %d", pm.CPUs, codebox.MaxSandboxCPUs)
			default:
				cfg.CPUs = pm.CPUs
			}
		}
		if !envIsSetNonEmpty("CODEBOX_MEMORY_MB") {
			switch {
			case pm.MemoryMB == 0:
			case pm.MemoryMB < 0 || pm.MemoryMB > codebox.MaxSandboxMemoryMB:
				return cfg, fmt.Errorf("le manifeste du projet demande %d MiB ; le runtime de la sandbox accepte 1 à %d", pm.MemoryMB, codebox.MaxSandboxMemoryMB)
			default:
				cfg.MemoryMB = pm.MemoryMB
			}
		}
	}
	return cfg, nil
}

// enforceHostResourceLimits ensures the effective guest request, after env,
// manifest, and user defaults.runtime.config precedence have been applied,
// stays within detected host capacity. Only implicit built-in defaults are
// reduced automatically; explicit user, project, or environment choices fail
// above the hard ceiling.
func enforceHostResourceLimits(cfg codebox.Config, projectRoot string, reports ...*codebox.LaunchUX) (codebox.Config, error) {
	host, err := detectHostResourcesFn()
	if err != nil {
		return cfg, fmt.Errorf("impossible de déterminer la capacité CPU et mémoire du poste ; impossible d'appliquer la limite de ressources de la sandbox : %v", err)
	}
	if host.CPUs <= 0 || host.MemoryMB <= 0 {
		return cfg, fmt.Errorf("la détection des ressources du poste a renvoyé une capacité CPU ou mémoire incomplète ; impossible d'appliquer la limite de ressources de la sandbox")
	}
	pm, manifestErr := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectRoot))
	manifestPresent := manifestErr == nil
	if manifestErr != nil && !os.IsNotExist(manifestErr) {
		return cfg, fmt.Errorf("impossible d'inspecter les réglages de ressources du projet : %w", manifestErr)
	}
	userRC, hasUserRC, _ := userDefaultRuntimeConfig(codebox.RuntimeMicrosandbox)
	cpuExplicit := false
	if value, ok := os.LookupEnv("CODEBOX_CPUS"); ok && value != "" {
		cpuExplicit = true
	} else if manifestPresent && pm.CPUs != 0 {
		cpuExplicit = true
	} else if hasUserRC && userRC.CPUs != 0 {
		cpuExplicit = true
	}
	memoryExplicit := false
	if value, ok := os.LookupEnv("CODEBOX_MEMORY_MB"); ok && value != "" {
		memoryExplicit = true
	} else if manifestPresent && pm.MemoryMB != 0 {
		memoryExplicit = true
	} else if hasUserRC && userRC.MemoryMB != 0 {
		memoryExplicit = true
	}
	maxCPUs := codebox.MaxGuestCPUs(host.CPUs)
	maxMemoryMB := codebox.MaxGuestMemoryMB(host.MemoryMB)
	if maxCPUs < 1 {
		return cfg, fmt.Errorf("la détection des ressources du poste ne signale aucun processeur logique disponible pour la sandbox")
	}
	if maxMemoryMB < 1 {
		return cfg, fmt.Errorf("la mémoire du poste est trop faible pour allouer la mémoire de la sandbox")
	}
	if !cpuExplicit && cfg.CPUs > codebox.RecommendedDefaultGuestCPUs(host.CPUs) {
		cfg.CPUs = codebox.RecommendedDefaultGuestCPUs(host.CPUs)
	}
	if !memoryExplicit && cfg.MemoryMB > codebox.RecommendedDefaultGuestMemoryMB(host.MemoryMB) {
		cfg.MemoryMB = codebox.RecommendedDefaultGuestMemoryMB(host.MemoryMB)
	}
	if err := codebox.ValidateGuestResources(host, cfg.CPUs, cfg.MemoryMB); err != nil {
		return cfg, err
	}
	for _, warning := range codebox.GuestResourceWarnings(host, cfg.CPUs, cfg.MemoryMB) {
		if len(reports) > 0 && reports[0] != nil && reports[0].Terminal {
			reports[0].AddWarning("ressources du poste limitées ; détail : codebox doctor")
		} else {
			fmt.Fprintf(os.Stderr, "Attention : %s\n", warning)
		}
	}
	return cfg, nil
}
