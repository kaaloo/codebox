package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/mattn/go-runewidth"
)

// initCmd implements `codebox init` (P12b): the minimal project setup. The
// decisions and the files they produce live in internal/codebox/initwizard.go;
// this file renders the questions and owns the non-TTY contract.
//
//	init                                      # interactive, every question defaulted
//	init --root <dir> --runtime agent-vm ...  # non-interactive, all inputs on the command line
//	init --replace                        # allow replacing an existing manifest
//	init --yes                            # accept the review without asking
//
// Non-TTY contract (P12 acceptance): with no terminal, the command never
// waits. It fails and names exactly which inputs are missing, so a script can
// supply them on the next run.
func initCmd(args []string) (int, error) {
	inv, err := newDefaultInvocation()
	if err != nil {
		return 1, err
	}
	return initCmdWithInvocation(inv, args)
}

func initCmdWithInvocation(inv InvocationContext, args []string) (int, error) {
	// Help wins wherever it appears, and needs no terminal.
	for _, a := range args {
		if a == "--help" || a == "-h" {
			initUsage()
			return 0, nil
		}
	}
	opts, err := parseInitArgsWithInvocation(inv, args)
	if err != nil {
		return 2, err
	}
	if err := validateInitOptions(opts); err != nil {
		return 2, err
	}
	tty := initTTYFn()
	if !tty && !opts.Yes {
		return 1, errors.New(ui18n.T("init.err.non_tty_requires_yes"))
	}
	if tty && !opts.Yes && !initStdoutTTYFn() {
		return 1, errors.New(ui18n.Tf("init.err.stdout_not_tty", map[string]any{"DevNull": os.DevNull}))
	}
	if tty && !opts.Yes {
		opts = initOptionsWithDisplayedRoot(opts)
		// Keep one reader for any legacy credential-stage fallback. The combined
		// interactive flow itself is Huh-only; scripts use flags and --yes.
		in := bufio.NewReaderSize(os.Stdin, 1)
		if projectManifestExistsAt(opts.Root) {
			if opts.Advanced && !opts.Replace {
				// Interactive `codebox init --advanced` on an already-configured
				// project opens the expert settings screen directly and saves the
				// updated manifest instead of repeating the 6 screens and failing
				// before the expert screen (#506).
				opts.Replace = true
				opts.AdvancedOnly = true
				return initRun(opts, in, tty)
			}
			if !opts.Replace {
				replace, err := confirmInitReplaceFn(opts.Root)
				if err != nil {
					return 1, err
				}
				if !replace {
					fmt.Println(ui18n.T("init.replace.kept"))
					return 0, nil
				}
				opts.Replace = true
			}
		}
		return combinedFirstRunFn(opts, in)
	}
	return initRun(opts, bufio.NewReader(os.Stdin), tty)
}

var confirmInitReplaceFn = func(root string) (bool, error) {
	manifestPath := codebox.ProjectManifestPath(root)
	if pc, err := codebox.DiscoverProject(root); err == nil {
		manifestPath = codebox.ProjectManifestPath(pc.Root)
	}
	desc := ui18n.Tf("init.replace.confirm_desc", map[string]any{"Path": manifestPath})
	if wizardHuhFn() {
		return huhConfirm(ui18n.T("init.replace.confirm_title"), desc, true)
	}
	fmt.Fprintln(os.Stderr, desc)
	fmt.Fprint(os.Stderr, ui18n.T("init.replace.confirm_prompt"))
	reply, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(reply)) {
	case "n", "non", "no":
		return false, nil
	default:
		return true, nil
	}
}

func projectManifestExistsAt(root string) bool {
	pc, err := codebox.DiscoverProject(root)
	if err != nil {
		return false
	}
	_, err = codebox.DefaultFS.ReadFile(codebox.ProjectManifestPath(pc.Root))
	return err == nil
}

func initOptionsWithDisplayedRoot(opts initOptions) initOptions {
	if opts.Root == "" {
		opts.Root, _ = os.Getwd()
	}
	if opts.Set == nil {
		opts.Set = make(map[string]bool)
	}
	opts.Set["root"] = true
	return opts
}

var initProviderCredentialCheckFn = func() error {
	_, err := resolveOpenAICompatibleKeyForDefaultCatalogue()
	return err
}

var runInitSetupFn = setupRunCmd

var initTTYFn = isTTY

var initStdoutTTYFn = stdoutIsTTY

func initSetupNeeded() (bool, error) {
	// Global setup owns the account credential and default settings. A
	// project's credentialRef is not evidence that global setup is missing.
	err := initProviderCredentialCheckFn()
	if errors.Is(err, codebox.ErrCredentialNotFound) {
		return true, nil
	}
	// A store/keychain failure does not prove setup is missing. Leave the
	// existing init path available rather than converting an uncertain probe
	// into a new blocker.
	return false, nil
}

func ensureInitSetup(in *bufio.Reader) (bool, int, error) {
	needed, err := initSetupNeeded()
	if err != nil || !needed {
		return true, 0, err
	}
	if wizardHuhFn() {
		proceed, herr := huhConfirm(ui18n.T("init.setup.confirm_title"), ui18n.T("init.setup.confirm_desc"), true)
		if herr != nil || !proceed {
			fmt.Println(ui18n.T("init.setup.later"))
			return false, 0, nil
		}
	} else {
		answer, ok := promptLine(in, ui18n.T("init.setup.confirm_prompt"))
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "n", "non", "no":
			fmt.Println(ui18n.T("init.setup.later"))
			return false, 0, nil
		}
		if !ok {
			fmt.Println(ui18n.T("init.setup.later"))
			return false, 0, nil
		}
	}
	code, err := runInitSetupFn(false)
	if err != nil || code != 0 {
		return false, code, err
	}
	return true, 0, nil
}

func printInitIntro(root string, in *bufio.Reader) bool {
	if root == "" {
		root, _ = os.Getwd()
	}
	project := filepath.Base(filepath.Clean(root))
	if project == "." || project == string(filepath.Separator) || project == "" {
		project = root
	}
	home, _ := os.UserHomeDir()
	if home != "" {
		if rel, err := filepath.Rel(home, root); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			root = filepath.Join("~", rel)
		}
	}
	fmt.Println(ui18n.Tf("init.intro", map[string]any{"Project": project, "Root": root}))
	_, ok := promptLine(in, "")
	return ok
}

// initOptions is the flag surface, and doubles as the answers already supplied
// on the command line.
type initOptions struct {
	Root            string
	Runtime         string
	Isolation       string
	Harness         string
	Model           string
	Models          []string
	LocalServer     string
	CPUs            int
	MemoryMB        int
	CredentialRef   string
	CredentialStore string
	Providers       []codebox.ProviderSettings
	GitHub          bool
	Skills          []string
	MCPConnectors   []string
	SkillsLocalOnly bool
	Replace         bool
	Yes             bool
	// Advanced opens the expert settings screen once, after the wizard's
	// questions and before the configuration is applied (#333). It has no
	// effect on non-interactive runs.
	Advanced bool
	// AdvancedOnly skips the standard wizard screens and opens the expert
	// settings directly when reconfiguring an existing project (#506).
	AdvancedOnly bool
	// Combined selects the approved six-screen first-run defaults. It changes
	// presentation only; planning, application and trust checks stay shared.
	Combined bool
	// DefaultModel is resolved from the selected provider for the combined flow.
	// Unlike an explicit --model flag, it remains editable in advanced settings.
	DefaultModel string
	// FromLaunch records that the launch flow is driving the setup, which only
	// changes the closing message.
	FromLaunch   bool
	hostCPUs     int
	hostMemoryMB int
	maxCPUs      int
	maxMemoryMB  int
	// Invocation carries the CLI InvocationContext (plugin registry and
	// credential-store selection) across offerProjectInit, combinedFirstRun,
	// and initRun without rebuilding registries or consulting ambient globals.
	Invocation *InvocationContext
	// Set records which fields came from the command line, so the interactive
	// flow only asks for what is missing and the non-TTY flow knows what to
	// report.
	Set map[string]bool
}

func parseInitArgs(args []string) (initOptions, error) {
	return parseInitArgsWithInvocation(InvocationContext{}, args)
}

func parseInitArgsWithInvocation(inv InvocationContext, args []string) (initOptions, error) {
	opts := initOptions{Set: map[string]bool{}}
	if inv.Registry != nil || inv.ExplicitStore != "" || inv.StoreScope != "" || inv.SecretSource != "" || inv.Fallback {
		invCopy := inv
		opts.Invocation = &invCopy
	}
	ensureReg := func() error {
		if inv.Registry != nil {
			return nil
		}
		var err error
		inv, err = inv.EnsureRegistry()
		if err != nil {
			return err
		}
		invCopy := inv
		opts.Invocation = &invCopy
		return nil
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		value := func() (string, error) {
			if i+1 >= len(args) {
				return "", errors.New(ui18n.Tf("init.err.flag_requires_value", map[string]any{"Flag": a}))
			}
			// A following flag is not a value: `init --root --yes` must be
			// reported as a missing value rather than as a root named
			// "--yes", which would fail later as an incomprehensible path.
			if strings.HasPrefix(args[i+1], "-") {
				return "", errors.New(ui18n.Tf("init.err.flag_requires_value_got_option", map[string]any{"Flag": a, "Got": args[i+1]}))
			}
			i++
			return args[i], nil
		}
		switch {
		case a == "--replace":
			opts.Replace = true
		case a == "--yes" || a == "-y":
			opts.Yes = true
		case a == "--advanced":
			opts.Advanced = true
		case a == "--github":
			opts.GitHub, opts.Set["github"] = true, true
		case a == "--skill":
			v, err := value()
			if err != nil {
				return opts, err
			}
			if opts.Set["clear-skills"] {
				return opts, errors.New(ui18n.T("init.err.skill_clear_conflict"))
			}
			opts.Skills = append(opts.Skills, v)
			opts.Set["skills"] = true
		case a == "--clear-skills":
			if opts.Set["skills"] {
				return opts, errors.New(ui18n.T("init.err.skill_clear_conflict"))
			}
			opts.Set["clear-skills"], opts.Set["skills"] = true, true
		case a == "--mcp":
			v, err := value()
			if err != nil {
				return opts, err
			}
			if opts.Set["clear-mcps"] {
				return opts, errors.New(ui18n.T("init.err.mcp_clear_conflict"))
			}
			opts.MCPConnectors = append(opts.MCPConnectors, v)
			opts.Set["mcps"] = true
		case a == "--clear-mcps":
			if opts.Set["mcps"] {
				return opts, errors.New(ui18n.T("init.err.mcp_clear_conflict"))
			}
			opts.Set["clear-mcps"], opts.Set["mcps"] = true, true
		case a == "--local-only-skills" || a == "--versioned-skills":
			if opts.Set["skills-storage"] {
				return opts, errors.New(ui18n.T("init.err.single_skills_storage"))
			}
			opts.Set["skills-storage"] = true
			opts.SkillsLocalOnly = a == "--local-only-skills"
		case a == "--root":
			v, err := value()
			if err != nil {
				return opts, err
			}
			opts.Root, opts.Set["root"] = v, true
		case a == "--runtime" || strings.HasPrefix(a, "--runtime="):
			var v string
			if a == "--runtime" {
				var err error
				v, err = value()
				if err != nil {
					return opts, err
				}
			} else {
				v = strings.TrimSpace(strings.TrimPrefix(a, "--runtime="))
				if v == "" {
					return opts, errors.New(ui18n.Tf("init.err.flag_requires_value", map[string]any{"Flag": "--runtime"}))
				}
			}
			if opts.Set["runtime"] && opts.Runtime != v {
				return opts, errors.New(ui18n.T("init.err.single_runtime"))
			}
			opts.Runtime, opts.Set["runtime"] = v, true
		case a == "--isolation" || strings.HasPrefix(a, "--isolation="):
			var v string
			if a == "--isolation" {
				var err error
				v, err = value()
				if err != nil {
					return opts, err
				}
			} else {
				v = strings.TrimSpace(strings.TrimPrefix(a, "--isolation="))
				if v == "" {
					return opts, errors.New(ui18n.Tf("init.err.flag_requires_value", map[string]any{"Flag": "--isolation"}))
				}
			}
			if opts.Set["isolation"] && opts.Isolation != v {
				return opts, errors.New(ui18n.T("init.err.single_isolation"))
			}
			opts.Isolation, opts.Set["isolation"] = v, true
		case a == "--credential-store" || strings.HasPrefix(a, "--credential-store="):
			var v string
			if a == "--credential-store" {
				var err error
				v, err = value()
				if err != nil {
					return opts, err
				}
			} else {
				v = strings.TrimSpace(strings.TrimPrefix(a, "--credential-store="))
				if v == "" {
					return opts, errors.New(ui18n.T("init.err.credential_store_requires_id"))
				}
			}
			if opts.Set["credential-store"] && opts.CredentialStore != v {
				return opts, errors.New(ui18n.T("init.err.single_credential_store"))
			}
			opts.CredentialStore, opts.Set["credential-store"] = v, true
		case a == "--harness" || strings.HasPrefix(a, "--harness="):
			return opts, errors.New(ui18n.T("init.err.harness_removed"))
		case a == "--agent" || strings.HasPrefix(a, "--agent="):
			var v string
			if a == "--agent" {
				var err error
				v, err = value()
				if err != nil {
					return opts, err
				}
			} else {
				v = strings.TrimSpace(strings.TrimPrefix(a, "--agent="))
				if v == "" {
					return opts, errors.New(ui18n.Tf("init.err.flag_requires_value", map[string]any{"Flag": "--agent"}))
				}
			}
			if err := ensureReg(); err != nil {
				return opts, err
			}
			ag, err := inv.Registry.ResolveAgent(v)
			if err != nil {
				return opts, err
			}
			v = ag.Meta().ID
			if opts.Set["harness"] && opts.Harness != v {
				return opts, errors.New(ui18n.T("init.err.single_agent"))
			}
			opts.Harness, opts.Set["harness"] = v, true
		case a == "--model":
			v, err := value()
			if err != nil {
				return opts, err
			}
			opts.Model, opts.Set["model"] = v, true
		case a == "--local-server":
			v, err := value()
			if err != nil {
				return opts, err
			}
			opts.LocalServer, opts.Set["local-server"] = v, true
		case a == "--provider":
			v, err := value()
			if err != nil {
				return opts, err
			}
			if err := ensureReg(); err != nil {
				return opts, err
			}
			if _, err := inv.Registry.Provider(v); err != nil {
				return opts, fmt.Errorf("--provider: %w", err)
			}
			opts.Providers = append(opts.Providers, codebox.ProviderSettings{Kind: codebox.ProviderKind(v)})
			opts.Set["providers"] = true
		case a == "--credential-ref":
			v, err := value()
			if err != nil {
				return opts, err
			}
			opts.CredentialRef, opts.Set["credential-ref"] = v, true
		case a == "--cpus":
			v, err := value()
			if err != nil {
				return opts, err
			}
			n, err := strconv.Atoi(v)
			if err != nil {
				return opts, errors.New(ui18n.Tf("init.err.cpus_integer", map[string]any{"Value": v}))
			}
			opts.CPUs, opts.Set["cpus"] = n, true
		case a == "--memory-mb":
			v, err := value()
			if err != nil {
				return opts, err
			}
			n, err := codebox.ParseMemorySize(v)
			if err != nil {
				return opts, fmt.Errorf("--memory-mb: %w", err)
			}
			opts.MemoryMB, opts.Set["memory-mb"] = n, true
		default:
			return opts, errors.New(ui18n.Tf("init.err.unknown_option", map[string]any{"Option": a}))
		}
	}
	return opts, nil
}

// initNoAnswerError implements the cancellation sentinel for the interactive
// line wizard while rendering its message dynamically in the active locale.
type initNoAnswerError struct{}

func (initNoAnswerError) Error() string {
	return ui18n.T("init.err.no_answer")
}

// initRun is the testable core: the reader and the TTY verdict are passed in,
// so the non-TTY contract can be exercised without a terminal.
// errInitNoAnswer is the cancellation signal for the interactive line wizard:
// a closed input is a refusal to answer, never consent to apply defaults.
var errInitNoAnswer error = initNoAnswerError{}

func initRun(opts initOptions, in *bufio.Reader, tty bool) (code int, err error) {
	answers := codebox.InitAnswers{
		Root:               opts.Root,
		Runtime:            codebox.Runtime(opts.Runtime),
		Isolation:          codebox.Isolation(opts.Isolation),
		Harness:            opts.Harness,
		Model:              opts.Model,
		Models:             append([]string(nil), opts.Models...),
		ModelsSet:          opts.Set["models"],
		CPUs:               opts.CPUs,
		MemoryMB:           opts.MemoryMB,
		CredentialRef:      opts.CredentialRef,
		Providers:          append([]codebox.ProviderSettings(nil), opts.Providers...),
		GitHubWorkflow:     opts.GitHub,
		Skills:             opts.Skills,
		MCPConnectors:      opts.MCPConnectors,
		MCPsSet:            opts.Set["mcps"],
		SkillsSet:          opts.Set["skills"],
		SkillsLocalOnly:    opts.SkillsLocalOnly,
		SkillsLocalOnlySet: opts.Set["skills-storage"],
	}
	if answers.Root == "" {
		if cwd, err := os.Getwd(); err == nil {
			answers.Root = cwd
		}
	}
	// The root is the one answer that cannot be defaulted by the engine from
	// nothing, and in a script it is the most likely thing to be wrong.
	if !tty && !opts.Set["root"] {
		return 1, errors.New(ui18n.T("init.err.no_tty_missing_root"))
	}
	answers = seedInitAnswersFromManifest(opts, answers)
	answers, err = resolveInitProviders(opts, answers)
	if err != nil {
		return 1, err
	}
	if !opts.Combined && !opts.Set["model"] && opts.DefaultModel == "" && (opts.Set["providers"] || (answers.LocalServerCleared && answers.Model == "")) {
		providers, err := resolveWizardProviders(opts.registry(), answers.Providers)
		if err != nil {
			return 1, err
		}
		needDefault := opts.Set["providers"] || !hasDefaultOpenAICompatibleProvider(providers)
		if needDefault {
			var defaultModel string
			if answers.LocalServerCleared {
				targets := providerTargets(providers)
				for _, m := range answers.Models {
					if _, ok := core.ResolveModelRef(m, targets); ok {
						defaultModel = m
						break
					}
				}
			}
			if defaultModel == "" {
				var err error
				defaultModel, err = firstRunDefaultModelWithContext(initCatalogueContext(opts), answers.Root, providers)
				if err != nil {
					if !opts.Advanced || !tty || opts.Yes {
						return 1, err
					}
					fmt.Fprintln(os.Stderr, ui18n.Tf("init.warn.generic", map[string]any{"Message": err}))
				}
			}
			if defaultModel != "" {
				opts.DefaultModel = defaultModel
				if answers.LocalServerCleared {
					answers.Model = defaultModel
				} else {
					answers = seedInitAnswersFromManifest(opts, answers)
				}
			}
		}
	}

	// The catalogue check reads the credential reference of the project being
	// configured, not of whatever directory the caller happens to run from,
	// and it resolves the root the same way the engine will (a path inside a
	// worktree refers to the worktree's manifest).
	initCatalogueCtx := initCatalogueContext(opts)
	conciseCombined := opts.Combined && !opts.Advanced && tty && !opts.Yes
	wizardHostResources := codebox.HostResources{}
	wizard := codebox.InitWizard{
		Registry:      opts.registry(),
		HostResources: &wizardHostResources,
		ResolveSkills: resolveInitProjectSkillsFn,
		VerifySkills:  verifyInitProjectSkillsFn,
		Expert:        initExpertFlags(opts),
		ResolveDefaultModel: func() string {
			if path, err := codebox.UserSettingsPath(); err == nil {
				if us, err := codebox.ReadUserSettings(codebox.DefaultFS, path); err == nil && us.DefaultModel != "" {
					return canonicalOpenAICompatibleModelRef(us.DefaultModel)
				}
			}
			return ""
		},
		ValidateModel: func(model string) (string, error) {
			root := answers.Root
			if pc, err := codebox.DiscoverProject(root); err == nil {
				root = pc.Root
			}
			return validateCatalogueModelForInit(initCatalogueCtx, root, answers.Providers, model)
		},
	}
	if conciseCombined {
		wizard.Print = func(string) {}
	}
	// Flags are validated before any question: a typo on the command line must
	// not send the user through six prompts to learn about it.
	if err := validateInitOptions(opts); err != nil {
		return 2, err
	}
	hostResources, hostErr := detectHostResourcesFn()
	if hostErr != nil {
		return 1, errors.New(ui18n.Tf("init.err.host_resources_detect", map[string]any{"Err": hostErr}))
	}
	if hostResources.CPUs <= 0 || hostResources.MemoryMB <= 0 {
		return 1, errors.New(ui18n.T("init.err.host_resources_incomplete"))
	}
	wizardHostResources = hostResources
	opts.hostCPUs = hostResources.CPUs
	opts.hostMemoryMB = hostResources.MemoryMB
	opts.maxCPUs = codebox.MaxGuestCPUs(hostResources.CPUs)
	opts.maxMemoryMB = codebox.MaxGuestMemoryMB(hostResources.MemoryMB)
	if opts.maxCPUs < 1 {
		return 1, errors.New(ui18n.T("init.err.host_no_cpus"))
	}
	if opts.maxMemoryMB < 1 {
		return 1, errors.New(ui18n.T("init.err.host_memory_too_low"))
	}
	if opts.Set["cpus"] && opts.CPUs > opts.maxCPUs {
		return 2, errors.New(ui18n.Tp("init.err.cpus_exceeds_host", opts.maxCPUs, map[string]any{"Requested": opts.CPUs}))
	}
	if opts.Set["memory-mb"] && opts.MemoryMB > opts.maxMemoryMB {
		return 2, errors.New(ui18n.Tf("init.err.memory_exceeds_host", map[string]any{
			"Requested": codebox.FormatMemorySize(opts.MemoryMB),
			"Max":       codebox.FormatMemorySize(opts.maxMemoryMB),
		}))
	}
	if !opts.Set["cpus"] && opts.maxCPUs == 1 {
		if answers.CPUs > opts.maxCPUs {
			answers.CPUs = 0
		}
		if tty && !opts.Yes {
			fmt.Println(ui18n.T("init.notice.single_cpu_auto"))
		}
	}
	var plan codebox.InitPlan
	// The wizard applies the configuration as soon as its questions pass
	// (#333): there is no confirmation screen. askQuestions gates the
	// default-path questions; only the GitHub re-probe below reopens them.
	askQuestions := !opts.AdvancedOnly
	interactiveReview := tty && !opts.Yes
	// --advanced opens the expert settings once, after the questions (#333).
	advancedDone := !opts.Advanced
	for {
		useHuh := tty && !opts.Yes && wizardHuhFn()
		if tty && !opts.Yes && askQuestions {
			if useHuh {
				answers, err = askInitQuestionsHuh(opts, answers)
				if err != nil {
					return 1, err
				}
			} else {
				answers, err = askInitQuestions(in, opts, answers)
				if err != nil {
					return 1, err
				}
			}
		}
		answers = reconcileInitDefaultModelWithHarness(opts, answers)
		if !opts.Set["cpus"] && opts.maxCPUs == 1 && answers.CPUs > opts.maxCPUs {
			// The only valid whole-core choice is automatic; discard an
			// oversized legacy manifest value so init --replace can repair it.
			answers.CPUs = 0
		}
		// Inherited settings may be invalid on this host or against today's
		// catalogue. Let interactive replacement repair them before Plan can
		// reject them, without weakening flag or non-interactive validation.
		if tty && !opts.Yes && opts.Replace {
			if field, repairErr := invalidInheritedInitSetting(opts, answers); repairErr != nil {
				fmt.Printf("\n%s\n", ui18n.Tf("init.notice.repair_inherited", map[string]any{"Err": repairErr}))
				askQuestions = false
				if field == "runtime" {
					// An invalid runtime goes back to the VM step (#333),
					// not to the expert settings screen.
					if useHuh {
						answers, err = askVMStepHuh(opts, answers)
					} else {
						if _, readErr := in.Peek(1); readErr != nil {
							return 1, fmt.Errorf("%s %w", ui18n.T("init.err.no_answer_prefix"), readErr)
						}
						answers, err = askVMStepLine(in, opts, answers)
					}
				} else {
					answers.Advanced = true
					if useHuh {
						answers, err = askInitAdvancedHuh(opts, answers)
					} else {
						if _, readErr := in.Peek(1); readErr != nil {
							return 1, fmt.Errorf("%s %w", ui18n.T("init.err.no_answer_prefix"), readErr)
						}
						answers, err = askInitAdvancedLine(in, opts, answers)
					}
				}
				if err != nil {
					return 1, err
				}
				continue
			}
		}
		guestCPUs := answers.CPUs
		if guestCPUs <= 0 {
			guestCPUs = codebox.RecommendedDefaultGuestCPUs(hostResources.CPUs)
		}
		guestMemoryMB := answers.MemoryMB
		if guestMemoryMB <= 0 {
			guestMemoryMB = codebox.RecommendedDefaultGuestMemoryMB(hostResources.MemoryMB)
		}
		if err := codebox.ValidateGuestResources(hostResources, guestCPUs, guestMemoryMB); err != nil {
			return 1, err
		}
		if answers.GitHubWorkflow {
			// Re-verify immediately before writing, with the same check the
			// question used: an origin, a stored token, and the rights the
			// workflow needs. A token revoked between the question and this
			// point is refused here, before anything is written (#169).
			status := githubInitProbeFn(answers.Root)
			var blocked error
			switch {
			case !status.HasOrigin:
				blocked = errors.New(ui18n.T("init.github.err.no_origin"))
			case status.TokenError != nil:
				// A store that cannot be read is not a missing token: the
				// remedy is to unlock it, and saying "add a token" would send
				// the user down the wrong path.
				blocked = fmt.Errorf("%s %w", ui18n.T("init.github.err.store_unreadable"), status.TokenError)
			case !status.HasToken:
				blocked = errors.New(ui18n.T("init.github.err.no_token"))
			case status.Rights != codebox.GitHubRepoRightsOK:
				blocked = errors.New(gitHubRightsMessage(status))
			}
			if blocked != nil {
				// Reopening only helps when the GitHub step will run again:
				// --github skips that step, so continuing would re-ask every
				// other question and block here forever. Fail with the cause
				// named in that case, and in any run with nobody to re-ask.
				if !tty || opts.Yes || opts.Set["github"] {
					return 1, blocked
				}
				fmt.Printf("\n%s\n", ui18n.Tf("init.github.notice.changed", map[string]any{"Err": blocked}))
				fmt.Println(ui18n.T("init.github.notice.reopening"))
				askQuestions = true
				continue
			}
			answers.GitHubRemote = status.Remote
		}
		answers.Replace = opts.Replace
		plan, err = wizard.Plan(answers)
		if err != nil {
			return 1, err
		}
		if tty && !opts.Yes && !advancedDone {
			// --advanced opens the expert settings once, before any manifest
			// replacement check or write (#333, #506).
			advancedDone = true
			askQuestions = false
			answers.Advanced = true
			if useHuh {
				answers, err = askInitAdvancedHuh(opts, answers)
			} else {
				if _, readErr := in.Peek(1); readErr != nil {
					return 1, fmt.Errorf("%s %w", ui18n.T("init.err.no_answer_prefix"), readErr)
				}
				answers, err = askInitAdvancedLine(in, opts, answers)
			}
			if err != nil {
				return 1, err
			}
			continue
		}
		allowReplace := opts.Replace || (tty && !opts.Yes && opts.Advanced)
		if plan.ExistingManifest != nil && !allowReplace {
			return 1, errors.New(ui18n.Tf("init.err.manifest_exists", map[string]any{"Path": plan.ManifestPath}))
		}
		// Interactive runs apply directly and get the recap afterwards
		// (#333); non-interactive runs keep the full review before the
		// write, since nobody is there to see a post-mortem.
		if !interactiveReview {
			fmt.Print(codebox.FormatInitReview(plan))
		}
		if !tty && !opts.Yes {
			resourceWarnings := codebox.GuestResourceWarnings(hostResources, plan.GuestCPUs, plan.GuestMemoryMB)
			if len(resourceWarnings) > 0 {
				return 1, errors.New(ui18n.T("init.err.non_tty_high_resources"))
			}
		}
		break
	}
	revokeContext7 := plan.ExistingManifest != nil && containsConnector(plan.ExistingManifest.MCPConnectors, "context7") && !containsConnector(plan.Answers.MCPConnectors, "context7")
	context7Revoked, context7Live := false, false
	if revokeContext7 {
		instance := codebox.InstanceName(plan.Answers.Root, filepath.Base(plan.Answers.Root))
		path := codebox.BindingApprovalsPath(mcpBindingStateDirFn(), instance)
		if err := codebox.RevokeBindingApproval(codebox.DefaultFS, path, codebox.CredentialContext7); err != nil {
			return 1, fmt.Errorf("%s %w", ui18n.T("init.err.context7_revoke_host"), err)
		}
		// The revoke is attempted regardless of the recorded runtime: the
		// recorded runtime can lag a runtime switch, and a preserved sandbox
		// from the previous runtime would keep its proxy registration (and
		// the guest's enabled connector) until its next boot. A nonexistent
		// instance is revoked=false, nil, so the call is safe when no
		// Microsandbox instance was ever created. When the control plane
		// cannot be reached to verify the instance, the deselection proceeds
		// with a warning: the host approval is already revoked (the primary
		// authorization), a stale registration in a preserved sandbox is
		// inert without it, and the next reconcile strips it because absence
		// is authoritative in the binding refresh.
		context7Revoked, context7Live, err = revokeMCPBindingFn(context.Background(), instance, codebox.CredentialContext7)
		if err != nil {
			if errors.Is(err, codebox.ErrLookupFailed) {
				fmt.Fprintln(os.Stderr, ui18n.Tf("init.warn.context7_revoke_lookup", map[string]any{"Instance": instance, "Err": err}))
				context7Revoked, context7Live = false, false
				err = nil
			} else {
				return 1, fmt.Errorf("%s %w", ui18n.T("init.err.context7_revoke_guest"), err)
			}
		}
	}
	reg := opts.registry()
	hasLocalProvider := false
	hasLoopbackProvider := false
	for _, p := range plan.Answers.Providers {
		if p.Kind == codebox.ProviderLocal {
			hasLocalProvider = true
		}
		if wizardProviderRequiresHostLoopback(reg, string(p.Kind)) {
			hasLoopbackProvider = true
		}
	}
	if hasLoopbackProvider && plan.Answers.Runtime != "" && !wizardRuntimeSupportsHostLoopback(reg, plan.Answers.Runtime) {
		if plan.Answers.Runtime != codebox.RuntimeAgentVM {
			return 1, errors.New(ui18n.Tf("init.err.local_server_requires_loopback", map[string]any{"Runtime": wizardRuntimeDisplayName(reg, plan.Answers.Runtime)}))
		}
		return 1, errors.New(ui18n.T("init.err.local_server_microsandbox_only"))
	}
	if plan.Answers.Model != "" && modelRefIsLocal(plan.Answers.Model, plan.Answers.Providers) && !hasLocalProvider {
		return 1, errors.New(ui18n.Tf("init.err.model_requires_local_server", map[string]any{"Model": plan.Answers.Model}))
	}
	allowReplace := opts.Replace || (tty && !opts.Yes && opts.Advanced)
	if err := wizard.Apply(plan, allowReplace); err != nil {
		if revokeContext7 {
			return 1, fmt.Errorf("%s %w", ui18n.T("init.err.apply_failed_context7_revoked"), err)
		}
		return 1, err
	}
	if plan.Answers.LocalServerCleared || (opts.Set["local-server"] && isClearLocalServerValue(opts.LocalServer)) {
		if err := removeLocalServerFromUserSettings(); err != nil {
			return 1, fmt.Errorf("%s %w", ui18n.T("init.err.local_server_remove_settings"), err)
		}
		fmt.Println(ui18n.T("init.notice.local_server_removed"))
	} else if opts.Set["local-server"] || plan.Answers.LocalServerApproved {
		for _, p := range plan.Answers.Providers {
			if p.Kind == codebox.ProviderLocal {
				if err := approveLocalServerInUserSettings(p); err != nil {
					return 1, fmt.Errorf("%s %w", ui18n.T("init.err.local_server_approve_settings"), err)
				}
				break
			}
		}
	}
	if revokeContext7 {
		if context7Revoked && context7Live {
			fmt.Println(ui18n.T("init.notice.context7_revoked_live"))
		} else if context7Revoked {
			fmt.Println(ui18n.T("init.notice.context7_revoked_stopped"))
		} else {
			fmt.Println(ui18n.T("init.notice.context7_revoked_host"))
		}
	}
	if plan.Answers.GitHubWorkflow {
		if err := approveGitHubForProjectFn(plan.Answers.Root); err != nil {
			return 1, fmt.Errorf("%s %w", ui18n.T("init.err.github_approve_failed"), err)
		}
		fmt.Println(ui18n.T("init.notice.github_approved"))
	}
	if interactiveReview {
		if conciseCombined {
			for _, warning := range plan.Warnings {
				fmt.Fprintln(os.Stderr, ui18n.Tf("init.warn.generic", map[string]any{"Message": warning}))
			}
			if codebox.InitPlanReplacesCreationFixed(plan) {
				fmt.Println(ui18n.T("init.notice.recreate_on_next_launch"))
			}
		} else {
			// The interactive recap lands after the write (#333): the wizard
			// applies directly, so this is the summary of what was done.
			fmt.Print(codebox.FormatInteractiveInitReview(plan))
		}
	}
	recordInitStats(plan.Answers)
	// The trailer is advice for the standalone command. When the launch flow
	// drives the setup, the launch is already continuing: telling the user to
	// run it would describe a step the code does not need.
	if opts.FromLaunch {
		if conciseCombined {
			fmt.Println(ui18n.T("init.done.configured"))
		} else {
			fmt.Printf("\n%s\n", ui18n.T("init.done.continuing_launch"))
		}
	} else if conciseCombined {
		fmt.Println(ui18n.T("init.done.launch_hint"))
	} else {
		fmt.Printf("\n%s\n", ui18n.T("init.done.launch_hint"))
	}
	return 0, nil
}

func recordInitAbandon(root, stage string) {
	codebox.RecordStatsEvent(codebox.DefaultFS, codebox.DefaultStateDir(), codebox.StatsEventInput{
		Kind: "abandon", Stage: stage, Version: version, ProjectRoot: root,
	})
}

// recordInitStats queues the non-nominative init summary. It is a no-op
// without consent, and it never carries the project path or name.
func recordInitStats(answers codebox.InitAnswers) {
	selectedSkills := map[string]bool{}
	for _, id := range answers.Skills {
		selectedSkills[id] = true
	}
	skills := map[string]bool{}
	for _, id := range answers.KnownSkills {
		skills[id] = selectedSkills[id]
	}
	for id := range selectedSkills {
		if _, known := skills[id]; !known {
			skills[id] = true
		}
	}
	selectedMCPs := map[string]bool{}
	for _, id := range answers.MCPConnectors {
		selectedMCPs[id] = true
	}
	mcps := map[string]bool{}
	for _, connector := range codebox.MCPConnectors() {
		mcps[connector.ID] = selectedMCPs[connector.ID]
	}
	for _, connector := range codebox.BrowserMCPs() {
		mcps[connector.ID] = selectedMCPs[connector.ID]
	}
	storage := "versioned"
	if answers.SkillsLocalOnly {
		storage = "local-only"
	}
	codebox.RecordStatsEvent(codebox.DefaultFS, codebox.DefaultStateDir(), codebox.StatsEventInput{
		Kind:        "init",
		Version:     version,
		ProjectRoot: answers.Root,
		Init: &codebox.InitStats{
			Skills:        skills,
			MCPs:          mcps,
			GitHubCase:    answers.GitHubCase,
			Advanced:      answers.Advanced,
			Harness:       initHarnessStatsValue(answers.Harness),
			Runtime:       string(answers.Runtime),
			Isolation:     string(answers.Isolation),
			SkillsStorage: storage,
		},
	})
}

func initHarnessStatsValue(harness string) string {
	if strings.TrimSpace(harness) == "" {
		return "opencode"
	}
	return harness
}

// invalidInheritedInitSetting reports the first inherited setting that this
// host or today's catalogue rejects. The returned field name routes the
// repair: "runtime" reopens the VM step, anything else opens the expert
// settings screen (#333).
func invalidInheritedInitSetting(opts initOptions, answers codebox.InitAnswers) (string, error) {
	reg := opts.registry()
	if !opts.Set["runtime"] {
		if _, err := wizardValidateRuntimeID(reg, string(answers.Runtime)); err != nil {
			return "runtime", err
		}
	}
	if !opts.Set["cpus"] && answers.CPUs != 0 && (answers.CPUs < 1 || answers.CPUs > opts.maxCPUs) {
		return "cpus", errors.New(ui18n.Tp("init.err.inherited_cpus_exceeds_host", opts.maxCPUs, map[string]any{"Requested": answers.CPUs}))
	}
	if !opts.Set["memory-mb"] && answers.MemoryMB != 0 && (answers.MemoryMB < 1 || answers.MemoryMB > opts.maxMemoryMB) {
		return "memory-mb", errors.New(ui18n.Tf("init.err.inherited_memory_exceeds_host", map[string]any{
			"Requested": codebox.FormatMemorySize(answers.MemoryMB),
			"Max":       codebox.FormatMemorySize(opts.maxMemoryMB),
		}))
	}
	if !opts.Set["model"] && strings.TrimSpace(answers.Model) != "" {
		if _, err := validateInitModelInputForProvidersWithRegistry(initCatalogueContext(opts), reg, answers.Root, answers.Providers, answers.Model, effectiveInitHarnessWithRegistry(reg, answers)); err != nil {
			return "model", err
		}
	}
	return "", nil
}

// reconcileInitDefaultModelWithHarness keeps automatic defaults distinct from
// explicit answers. If the provider-resolved default cannot run on an agent
// requiring reliable tool streams, clear it so InitWizard applies its fallback
// instead of rejecting a model the user never explicitly chose.
func reconcileInitDefaultModelWithHarness(opts initOptions, answers codebox.InitAnswers) codebox.InitAnswers {
	reg := opts.registry()
	if opts.DefaultModel != "" && answers.Model == opts.DefaultModel && wizardAgentRequiresReliableToolStream(reg, effectiveInitHarnessWithRegistry(reg, answers)) && codebox.PiUnsupportedModelReason(answers.Model) != "" {
		answers.Model = ""
	}
	return answers
}

func initProviderKindSelected(providers []codebox.ProviderSettings, kind codebox.ProviderKind) bool {
	for _, provider := range providers {
		if provider.Kind == kind {
			return true
		}
	}
	return false
}

func initModelCompatibleWithProviders(model string, providerSettings []codebox.ProviderSettings) bool {
	return initModelCompatibleWithProvidersWithRegistry(nil, model, providerSettings)
}

func initModelCompatibleWithProvidersWithRegistry(reg *plugins.Registry, model string, providerSettings []codebox.ProviderSettings) bool {
	if len(providerSettings) == 0 {
		return false
	}
	allKindOnly := true
	for _, p := range providerSettings {
		if strings.TrimSpace(p.ID) != "" || strings.TrimSpace(p.Name) != "" || strings.TrimSpace(p.BaseURL) != "" {
			allKindOnly = false
			break
		}
	}
	fallbackKind := func() codebox.ProviderKind {
		if builtin, ok := core.ParseBuiltinModelRef(model); ok {
			return codebox.ProviderKind(builtin.ProviderKind)
		}
		return codebox.ProviderOpenAICompatible
	}
	if allKindOnly {
		return initProviderKindSelected(providerSettings, fallbackKind())
	}
	resolved, err := resolveWizardProviders(reg, providerSettings)
	if err != nil {
		return initProviderKindSelected(providerSettings, fallbackKind())
	}
	_, ok := core.ResolveModelRef(model, providerTargets(resolved))
	return ok
}

func seedInitAnswersFromManifest(opts initOptions, answers codebox.InitAnswers) codebox.InitAnswers {
	// Clear previous-project values first. If the new root has no manifest,
	// this leaves each non-flag answer at the built-in default instead of
	// carrying settings across projects. Flags remain the caller's explicit
	// choices.
	if !opts.Set["runtime"] {
		answers.Runtime = ""
		answers.RuntimeConfig = nil
	}
	if !opts.Set["isolation"] {
		answers.Isolation = ""
	}
	if !opts.Set["harness"] {
		answers.Harness = ""
		answers.AgentConfig = nil
	}
	if !opts.Set["model"] {
		answers.Model = opts.DefaultModel
	}
	if !opts.Set["models"] {
		answers.Models = nil
		answers.ModelsSet = false
	}
	if !opts.Set["cpus"] {
		answers.CPUs = 0
	}
	if !opts.Set["memory-mb"] {
		answers.MemoryMB = 0
	}
	if !opts.Set["credential-ref"] {
		answers.CredentialRef = ""
	}
	if !opts.Set["providers"] {
		answers.Providers = nil
	}
	if !opts.Set["github"] {
		answers.GitHubWorkflow = false
	}
	answers.GitHubRemote = codebox.GitHubRemote{}
	if !opts.Set["mcps"] {
		answers.MCPConnectors = nil
		answers.MCPsSet = false
	}
	if !opts.Set["skills"] {
		answers.Skills = nil
		answers.SkillsSet = false
	}
	if !opts.Set["skills-storage"] {
		answers.SkillsLocalOnly = false
		answers.SkillsLocalOnlySet = false
	}
	project, err := codebox.DiscoverProject(answers.Root)
	if err != nil {
		return answers
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(project.Root))
	if err != nil {
		return answers
	}
	if !opts.Set["runtime"] {
		answers.Runtime = codebox.Runtime(manifest.Runtime)
		if len(manifest.RuntimeConfig) > 0 && manifest.Runtime != "" && !isBuiltinRuntimeID(manifest.Runtime) {
			answers.RuntimeConfig = append(json.RawMessage(nil), manifest.RuntimeConfig...)
		}
	}
	if !opts.Set["isolation"] {
		answers.Isolation = codebox.Isolation(manifest.Isolation)
	}
	// The agent is part of what reconfiguration preserves: rerunning init on
	// a Pi project without --agent must not quietly write OpenCode back,
	// which is exactly what a non-interactive `init --replace --yes` would do.
	if !opts.Set["harness"] {
		answers.Harness = manifest.Harness
		if len(manifest.AgentConfig) > 0 && manifest.Harness != "" && !isBuiltinAgentID(manifest.Harness) {
			answers.AgentConfig = append(json.RawMessage(nil), manifest.AgentConfig...)
		}
	}
	reg := opts.registry()
	if !opts.Set["model"] {
		if opts.Set["models"] && opts.DefaultModel != "" {
			answers.Model = opts.DefaultModel
		} else if opts.DefaultModel != "" {
			compatible := initModelCompatibleWithProvidersWithRegistry(reg, manifest.Model, opts.Providers)
			if manifest.Model != "" && compatible {
				answers.Model = manifest.Model
			} else {
				answers.Model = opts.DefaultModel
			}
		} else {
			answers.Model = manifest.Model
		}
	}
	if !opts.Set["models"] && len(manifest.Models) > 0 {
		if opts.Set["providers"] {
			for _, raw := range manifest.Models {
				if initModelCompatibleWithProvidersWithRegistry(reg, raw, opts.Providers) {
					answers.Models = append(answers.Models, raw)
				}
			}
		} else {
			answers.Models = append([]string(nil), manifest.Models...)
		}
	}
	if !opts.Set["cpus"] {
		answers.CPUs = manifest.CPUs
	}
	if !opts.Set["memory-mb"] {
		answers.MemoryMB = manifest.MemoryMB
	}
	if !opts.Set["credential-ref"] {
		answers.CredentialRef = manifest.CredentialRef
	}
	if !opts.Set["providers"] {
		answers.Providers = append([]codebox.ProviderSettings(nil), manifest.Providers...)
	}
	if !opts.Set["mcps"] {
		answers.MCPConnectors = append([]string(nil), manifest.MCPConnectors...)
	}
	if !opts.Set["skills-storage"] {
		answers.SkillsLocalOnly = manifest.SkillsLocalOnly
	}
	return answers
}

// resolveInitProviders resolves the effective provider list once per selected
// root. An existing project list wins; an empty list uses machine defaults.
// The legacy/flag credentialRef mapping stays identical on every root change.
func resolveInitProviders(opts initOptions, answers codebox.InitAnswers) (codebox.InitAnswers, error) {
	userSettings, err := resolveProviderSettings()
	if err != nil {
		return answers, fmt.Errorf("%s %w", ui18n.T("init.err.read_providers"), err)
	}
	var explicitLocal *codebox.ProviderSettings
	clearLocal := opts.Set["local-server"] && isClearLocalServerValue(opts.LocalServer)
	effectiveUserSettings := append([]codebox.ProviderSettings(nil), userSettings...)
	if clearLocal {
		filteredUser := make([]codebox.ProviderSettings, 0, len(effectiveUserSettings))
		for _, p := range effectiveUserSettings {
			if p.Kind == codebox.ProviderLocal {
				continue
			}
			filteredUser = append(filteredUser, p)
		}
		effectiveUserSettings = filteredUser
		answers.LocalServerCleared = true
		if answers.Model != "" && modelRefIsLocal(answers.Model, userSettings) {
			answers.Model = ""
		}
		if len(answers.Models) > 0 {
			filteredModels := make([]string, 0, len(answers.Models))
			for _, raw := range answers.Models {
				if modelRefIsLocal(raw, userSettings) {
					continue
				}
				filteredModels = append(filteredModels, raw)
			}
			answers.Models = filteredModels
		}
	} else if opts.Set["local-server"] {
		localPS, err := resolveInitLocalServer(context.Background(), opts.LocalServer)
		if err != nil {
			return answers, err
		}
		explicitLocal = &localPS
		if len(effectiveUserSettings) == 0 {
			effectiveUserSettings = codebox.DefaultProviderSettings()
		}
		filteredUser := make([]codebox.ProviderSettings, 0, len(effectiveUserSettings)+1)
		for _, p := range effectiveUserSettings {
			if p.Kind == codebox.ProviderLocal {
				continue
			}
			filteredUser = append(filteredUser, p)
		}
		effectiveUserSettings = append(filteredUser, localPS)
	} else if answers.LocalServerApproved {
		if localPS, ok := localProviderSetting(answers.Providers); ok {
			filteredUser := make([]codebox.ProviderSettings, 0, len(effectiveUserSettings)+1)
			for _, p := range effectiveUserSettings {
				if p.Kind == codebox.ProviderLocal {
					continue
				}
				filteredUser = append(filteredUser, p)
			}
			effectiveUserSettings = append(filteredUser, localPS)
		}
	}
	if opts.Set["providers"] {
		available := effectiveUserSettings
		if len(available) == 0 {
			available = codebox.DefaultProviderSettings()
		}
		selected := make([]codebox.ProviderSettings, 0, len(answers.Providers))
		for _, requested := range answers.Providers {
			if requested.Name != "" || requested.BaseURL != "" {
				selected = append(selected, requested)
				continue
			}
			found := false
			for _, candidate := range available {
				if candidate.Kind == requested.Kind {
					selected = append(selected, candidate)
					found = true
					break
				}
			}
			if !found {
				return answers, errors.New(ui18n.Tf("init.err.provider_not_configured", map[string]any{"Kind": requested.Kind}))
			}
		}
		answers.Providers = selected
	}
	if len(answers.Providers) == 0 {
		providers, err := resolveWizardProviders(opts.registry(), effectiveUserSettings)
		if err != nil {
			return answers, fmt.Errorf("%s %w", ui18n.T("init.err.resolve_providers"), err)
		}
		answers.Providers = providerSettingsOf(providers)
	} else {
		if clearLocal {
			filtered := make([]codebox.ProviderSettings, 0, len(answers.Providers))
			for _, p := range answers.Providers {
				if p.Kind == codebox.ProviderLocal {
					continue
				}
				filtered = append(filtered, p)
			}
			answers.Providers = filtered
		} else if explicitLocal != nil {
			filtered := make([]codebox.ProviderSettings, 0, len(answers.Providers)+1)
			for _, p := range answers.Providers {
				if p.Kind == codebox.ProviderLocal {
					continue
				}
				filtered = append(filtered, p)
			}
			answers.Providers = append(filtered, *explicitLocal)
		}
	}
	legacyRef := strings.TrimSpace(answers.CredentialRef)
	for i := range answers.Providers {
		if answers.Providers[i].Kind != codebox.ProviderOpenAICompatible {
			continue
		}
		id := strings.TrimSpace(answers.Providers[i].ID)
		if id != "" && id != string(codebox.ProviderOpenAICompatible) {
			continue
		}
		if opts.Set["credential-ref"] {
			answers.Providers[i].CredentialRef = legacyRef
		} else if legacyRef != "" && strings.TrimSpace(answers.Providers[i].CredentialRef) == "" {
			answers.Providers[i].CredentialRef = legacyRef
		}
	}
	if err := validateWizardProjectProviders(opts.registry(), answers.Providers, effectiveUserSettings); err != nil {
		return answers, fmt.Errorf("%s %w", ui18n.T("init.err.resolve_providers"), err)
	}
	return answers, nil
}

func isClearSelectionValue(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "none", "off", "aucun", "aucune":
		return true
	default:
		return false
	}
}

func isDefaultInput(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "default", "défaut", "defaut":
		return true
	default:
		return false
	}
}

func isClearLocalServerValue(raw string) bool {
	return isClearSelectionValue(raw)
}

// detectLocalModelServersFn is the probe seam for `--local-server auto`.
var detectLocalModelServersFn = codebox.DetectLocalModelServers

func resolveInitLocalServer(ctx context.Context, raw string) (codebox.ProviderSettings, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return codebox.ProviderSettings{}, errors.New(ui18n.T("init.err.local_server_invalid_value"))
	}
	if strings.EqualFold(v, "auto") {
		found := detectLocalModelServersFn(ctx, nil)
		if len(found) == 0 {
			return codebox.ProviderSettings{}, errors.New(ui18n.T("init.err.local_server_none_detected"))
		}
		return codebox.ProviderSettings{
			Kind:    codebox.ProviderLocal,
			Name:    found[0].Name,
			BaseURL: found[0].BaseURL,
		}, nil
	}
	name := ui18n.T("init.local_server.default_name")
	baseURL := v
	if port, err := strconv.Atoi(v); err == nil {
		baseURL = fmt.Sprintf("http://localhost:%d/v1", port)
		for _, known := range codebox.DefaultLocalServerPorts {
			if known.Port == port {
				name = known.Name
				break
			}
		}
	}
	resolved, err := codebox.ResolveProvider(codebox.ProviderSettings{
		Kind:    codebox.ProviderLocal,
		Name:    name,
		BaseURL: baseURL,
	})
	if err != nil {
		return codebox.ProviderSettings{}, fmt.Errorf("--local-server: %w", err)
	}
	return codebox.ProviderSettings{
		Kind:    codebox.ProviderLocal,
		Name:    resolved.Name,
		BaseURL: resolved.BaseURL,
	}, nil
}

func approveLocalServerInUserSettings(localPS codebox.ProviderSettings) error {
	path, err := codebox.UserSettingsPath()
	if err != nil {
		return err
	}
	us, err := codebox.ReadUserSettings(codebox.DefaultFS, path)
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		us = codebox.UserSettings{SchemaVersion: core.UserSettingsSchemaVersion}
	}
	base := us.Providers
	if len(base) == 0 {
		base = codebox.DefaultProviderSettings()
	}
	updated := make([]codebox.ProviderSettings, 0, len(base)+1)
	for _, p := range base {
		if p.Kind == codebox.ProviderLocal {
			continue
		}
		updated = append(updated, p)
	}
	updated = append(updated, localPS)
	us.Providers = updated
	return codebox.WriteUserSettings(codebox.DefaultFS, path, us)
}

// reconcileUserModelsWithoutLocal drops local provider entries from
// machine-wide saved models and replaces a dangling local default model with
// the first remaining model belonging to a remaining provider (or empty so the
// caller falls back cleanly).
func reconcileUserModelsWithoutLocal(models []string, defaultModel string, remaining []codebox.ProviderSettings) ([]string, string, bool) {
	return reconcileUserModelsWithoutLocalWithPrevious(models, defaultModel, nil, remaining)
}

func reconcileUserModelsWithoutLocalWithPrevious(models []string, defaultModel string, previous, remaining []codebox.ProviderSettings) ([]string, string, bool) {
	changed := false
	filtered := make([]string, 0, len(models))
	for _, raw := range models {
		if modelRefIsLocal(raw, previous) {
			changed = true
			continue
		}
		filtered = append(filtered, raw)
	}
	resolvedDefault := defaultModel
	if resolvedDefault != "" && modelRefIsLocal(resolvedDefault, previous) {
		changed = true
		resolvedDefault = ""
		effectiveRemaining := remaining
		if len(effectiveRemaining) == 0 {
			effectiveRemaining = codebox.DefaultProviderSettings()
		}
		for _, raw := range filtered {
			if initModelCompatibleWithProviders(raw, effectiveRemaining) {
				resolvedDefault = raw
				break
			}
		}
	}
	return filtered, resolvedDefault, changed
}

func removeLocalServerFromUserSettings() error {
	path, err := codebox.UserSettingsPath()
	if err != nil {
		return err
	}
	us, err := codebox.ReadUserSettings(codebox.DefaultFS, path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	updated := make([]codebox.ProviderSettings, 0, len(us.Providers))
	removed := false
	for _, p := range us.Providers {
		if p.Kind == codebox.ProviderLocal {
			removed = true
			continue
		}
		updated = append(updated, p)
	}
	filteredModels, reconciledDefault, modelsChanged := reconcileUserModelsWithoutLocalWithPrevious(us.Models, us.DefaultModel, us.Providers, updated)
	if !removed && !modelsChanged {
		return nil
	}
	us.Providers = updated
	us.Models = filteredModels
	us.DefaultModel = reconciledDefault
	return codebox.WriteUserSettings(codebox.DefaultFS, path, us)
}

// reseedInitAnswersForRootChange clears provider state inherited from the old
// root before reading the new target. A target without a manifest therefore
// uses machine defaults, never the previous project's providers.
func reseedInitAnswersForRootChange(opts initOptions, answers codebox.InitAnswers, newRoot string) (codebox.InitAnswers, error) {
	if newRoot == answers.Root {
		return answers, nil
	}
	if !opts.Set["providers"] {
		answers.Providers = nil
	}
	answers.Root = newRoot
	answers = seedInitAnswersFromManifest(opts, answers)
	return resolveInitProviders(opts, answers)
}

func containsConnector(ids []string, wanted string) bool {
	for _, id := range ids {
		if id == wanted {
			return true
		}
	}
	return false
}

var projectSkillCatalogueFn = codebox.ProjectSkillCatalogue
var resolveInitProjectSkillsFn = codebox.ResolveProjectSkills
var verifyInitProjectSkillsFn = func(ids []string, locks map[string]codebox.SkillLock) error {
	_, err := codebox.LoadLockedSkillPackages(ids, locks)
	return err
}
var detectHostResourcesFn = codebox.DetectHostResources

func currentProjectSkillSelection(root string, allowLegacy bool) ([]string, error) {
	project, err := codebox.DiscoverProject(root)
	if err != nil {
		return nil, err
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(project.Root))
	if os.IsNotExist(err) || (allowLegacy && errors.Is(err, codebox.ErrLegacySchema)) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !manifest.SkillsLocalOnly {
		return append([]string(nil), manifest.Skills...), nil
	}
	path, err := codebox.LocalSkillSelectionsPath(codebox.DefaultStateDir(), project.InstanceName())
	if err != nil {
		return nil, err
	}
	selection, err := codebox.ReadLocalSkillSelections(codebox.DefaultFS, path)
	if err != nil {
		return nil, err
	}
	return append([]string(nil), selection.Skills...), nil
}

// validateInitOptions rejects a bad flag value before any prompt runs. The
// engine validates everything again; this is only about failing early with the
// message a command-line user expects.
func validateInitOptions(opts initOptions) error {
	reg := opts.registry()
	if opts.Set["skills"] {
		if err := codebox.ValidateProjectSkillIDs(opts.Skills); err != nil {
			return err
		}
	}
	if opts.Set["runtime"] {
		rt, err := wizardValidateRuntimeID(reg, opts.Runtime)
		if err != nil {
			return err
		}
		if opts.Set["local-server"] && !isClearLocalServerValue(opts.LocalServer) && !wizardRuntimeSupportsHostLoopback(reg, rt) {
			if rt != codebox.RuntimeAgentVM {
				return errors.New(ui18n.Tf("init.err.local_server_flag_requires_loopback", map[string]any{"Runtime": wizardRuntimeDisplayName(reg, rt)}))
			}
			return errors.New(ui18n.T("init.err.local_server_flag_microsandbox_only"))
		}
		if opts.Set["providers"] {
			hasLoopback := false
			for _, p := range opts.Providers {
				if wizardProviderRequiresHostLoopback(reg, string(p.Kind)) {
					hasLoopback = true
					break
				}
			}
			if hasLoopback && !wizardRuntimeSupportsHostLoopback(reg, rt) {
				if rt != codebox.RuntimeAgentVM {
					return errors.New(ui18n.Tf("init.err.local_server_requires_loopback", map[string]any{"Runtime": wizardRuntimeDisplayName(reg, rt)}))
				}
				return errors.New(ui18n.T("init.err.local_server_microsandbox_only"))
			}
		}
	}
	if opts.Set["local-server"] {
		if isClearLocalServerValue(opts.LocalServer) {
			providersForLocalCheck := opts.Providers
			if len(providersForLocalCheck) == 0 {
				if us, ok := currentUserSettings(); ok {
					providersForLocalCheck = us.Providers
				}
			}
			if opts.Set["model"] && modelRefIsLocal(normalizeInitModelInput(opts.Model), providersForLocalCheck) {
				return errors.New(ui18n.T("init.err.local_server_clear_model_conflict"))
			}
		} else if !strings.EqualFold(strings.TrimSpace(opts.LocalServer), "auto") {
			if _, err := resolveInitLocalServer(context.Background(), opts.LocalServer); err != nil {
				return err
			}
		}
	}
	if opts.Set["isolation"] {
		if _, err := codebox.ResolveIsolation(opts.Isolation, ""); err != nil {
			return err
		}
	}
	// An explicit zero is not "use the default": the flag being present means
	// the caller wants to set the value, and 0 is outside the supported range.
	if opts.Set["cpus"] && (opts.CPUs < 1 || opts.CPUs > codebox.MaxSandboxCPUs) {
		return errors.New(ui18n.Tf("init.err.cpus_range", map[string]any{"Max": codebox.MaxSandboxCPUs, "Value": opts.CPUs}))
	}
	if opts.Set["memory-mb"] && (opts.MemoryMB < 1 || opts.MemoryMB > codebox.MaxSandboxMemoryMB) {
		return errors.New(ui18n.Tf("init.err.memory_range", map[string]any{"Max": codebox.MaxSandboxMemoryMB, "Value": opts.MemoryMB}))
	}
	if opts.Set["mcps"] {
		if _, err := codebox.ValidateMCPNewSelection(opts.MCPConnectors); err != nil {
			return err
		}
	}
	return nil
}

// askHarnessStepLine is the line-mode twin of askHarnessStepHuh (#333): it
// lists every registered AgentPlugin from opts.registry(), validates via the
// registry, and collects non-secret ConfigFields for custom agent plugins.
func askHarnessStepLine(in *bufio.Reader, opts initOptions, answers codebox.InitAnswers) (codebox.InitAnswers, error) {
	reg := opts.registry()
	agents := wizardAgentOrder(reg)
	agentIDs := make([]string, 0, len(agents))
	for _, ag := range agents {
		agentIDs = append(agentIDs, ag.Meta().ID)
	}
	if len(agentIDs) == 0 {
		agentIDs = []string{string(codebox.HarnessOpenCode), string(codebox.HarnessPi)}
	}
	fmt.Printf("\n%s\n", initHarnessStepTitle(opts))
	if len(agents) == 2 && agents[0].Meta().ID == string(codebox.HarnessOpenCode) && agents[1].Meta().ID == string(codebox.HarnessPi) {
		fmt.Println(ui18n.T("init.step.agent.builtin_summary"))
	} else {
		for _, ag := range agents {
			desc := strings.TrimSpace(ag.Meta().Description)
			if desc != "" {
				fmt.Println(ui18n.Tf("init.step.item_desc", map[string]any{"Name": ag.Meta().DisplayName, "Description": desc}))
			} else {
				fmt.Printf("  %s\n", ag.Meta().DisplayName)
			}
		}
	}
	current := effectiveInitHarnessWithRegistry(reg, answers)
	if resolved, err := wizardValidateAgentID(reg, current); err == nil {
		current = resolved
	} else {
		current = wizardDefaultAgentID(reg)
	}
	for {
		answer, ok := promptLine(in, ui18n.Tf("init.step.agent.prompt", map[string]any{
			"Current": current,
			"Options": strings.Join(agentIDs, "/"),
		}))
		if !ok {
			return answers, errInitNoAnswer
		}
		chosen := current
		if strings.TrimSpace(answer) != "" {
			resolved, err := wizardValidateAgentID(reg, answer)
			if err != nil {
				fmt.Println(ui18n.Tf("init.step.agent.invalid", map[string]any{"Options": strings.Join(agentIDs, ", ")}))
				continue
			}
			chosen = resolved
		}
		if strings.TrimSpace(answers.Harness) != chosen {
			answers.AgentConfig = nil
		}
		answers.Harness = chosen
		if reg != nil && !isBuiltinAgentID(chosen) {
			if ag, err := reg.Agent(chosen); err == nil {
				cfg, cerr := promptInitPluginConfigFields(context.Background(), ag.Meta(), ag.ConfigFields(), answers.AgentConfig, in)
				if cerr != nil {
					return answers, cerr
				}
				answers.AgentConfig = cfg
			}
		}
		return answers, nil
	}
}

// askVMStepLine is the line-mode twin of askVMStepHuh (#333): it enumerates
// OS-compatible RuntimePlugins from opts.registry(), prints plugin trust/install
// notices, and collects non-secret ConfigFields for custom runtime plugins.
func askVMStepLine(in *bufio.Reader, opts initOptions, answers codebox.InitAnswers) (codebox.InitAnswers, error) {
	if opts.Set["runtime"] {
		return answers, nil
	}
	reg := opts.registry()
	goos := goruntime.GOOS
	if reg != nil && reg.GOOS() != "" {
		goos = reg.GOOS()
	}
	runtimes := wizardRuntimeOrderForOS(reg, goos)
	runtimeIDs := make([]string, 0, len(runtimes))
	for _, rt := range runtimes {
		runtimeIDs = append(runtimeIDs, rt.Meta().ID)
	}
	if len(runtimeIDs) == 0 {
		runtimeIDs = []string{string(codebox.RuntimeMicrosandbox), string(codebox.RuntimeAgentVM)}
	}
	fmt.Printf("\n%s\n", initVMStepTitle(opts))
	if len(runtimes) == 2 && runtimeIDs[0] == string(codebox.RuntimeMicrosandbox) && runtimeIDs[1] == string(codebox.RuntimeAgentVM) {
		fmt.Println(ui18n.T("init.step.vm.builtin_summary"))
	} else {
		for _, rt := range runtimes {
			desc := strings.TrimSpace(rt.Meta().Description)
			if desc != "" {
				fmt.Println(ui18n.Tf("init.step.item_desc", map[string]any{"Name": rt.Meta().DisplayName, "Description": desc}))
			} else {
				fmt.Printf("  %s\n", rt.Meta().DisplayName)
			}
		}
	}
	current := effectiveInitRuntimeWithRegistry(reg, answers)
	if resolved, err := wizardValidateRuntimeID(reg, string(current)); err == nil {
		current = resolved
	} else {
		current = wizardDefaultRuntime(reg)
	}
	if notice := wizardRuntimeNotice(context.Background(), reg, current); notice != "" {
		fmt.Println(notice)
	}
	for {
		answer, ok := promptLine(in, ui18n.Tf("init.step.vm.prompt", map[string]any{
			"Current": string(current),
			"Options": strings.Join(runtimeIDs, "/"),
		}))
		if !ok {
			return answers, errInitNoAnswer
		}
		chosen := current
		if strings.TrimSpace(answer) != "" {
			resolved, err := wizardValidateRuntimeID(reg, answer)
			if err != nil {
				fmt.Printf("  %v.\n", err)
				continue
			}
			chosen = resolved
		}
		if answers.Runtime != chosen {
			answers.RuntimeConfig = nil
		}
		answers.Runtime = chosen
		if reg != nil && !isBuiltinRuntimeID(string(chosen)) {
			if rt, err := reg.Runtime(string(chosen)); err == nil {
				cfg, cerr := promptInitPluginConfigFields(context.Background(), rt.Meta(), rt.ConfigFields(), answers.RuntimeConfig, in)
				if cerr != nil {
					return answers, cerr
				}
				answers.RuntimeConfig = cfg
			}
		}
		return answers, nil
	}
}

// askInitQuestions prompts only for the decisions the command line did not
// supply, showing the value that will be used if the answer is empty — which
// is the flag's value when one was given, not the engine default. The expert
// settings (isolation, resources, credential reference) are not asked here:
// they open with --advanced (#333).
func askInitQuestions(in *bufio.Reader, opts initOptions, answers codebox.InitAnswers) (codebox.InitAnswers, error) {
	fmt.Println(ui18n.T("init.wizard.header"))
	fmt.Println()
	if !opts.Set["root"] {
		currentRoot := answers.Root
		fmt.Println(ui18n.Tf("init.step.root.header", map[string]any{"Root": answers.Root}))
		answer, ok := promptLine(in, ui18n.T("init.step.root.prompt"))
		if !ok {
			return answers, errInitNoAnswer
		}
		if strings.TrimSpace(answer) != "" {
			newRoot := strings.TrimSpace(answer)
			if newRoot != currentRoot {
				resolved, resolveErr := reseedInitAnswersForRootChange(opts, answers, newRoot)
				if resolveErr != nil {
					return answers, resolveErr
				}
				answers = resolved
			}
		}
	}
	// The harness and VM steps come after the root prompt: a root change
	// reseeds the answers from the target project's manifest, and asking
	// before it would wipe the user's fresh choices (#333).
	var stepErr error
	if !opts.Set["harness"] {
		answers, stepErr = askHarnessStepLine(in, opts, answers)
		if stepErr != nil {
			return answers, stepErr
		}
	}
	answers, stepErr = askVMStepLine(in, opts, answers)
	if stepErr != nil {
		return answers, stepErr
	}
	if !opts.Set["skills"] {
		catalogue, catalogueErr := projectSkillCatalogueFn(context.Background())
		if catalogueErr != nil {
			fmt.Fprintln(os.Stderr, ui18n.Tf("init.skills.warn.catalogue_unavailable", map[string]any{"Err": catalogueErr}))
		} else {
			for _, skill := range catalogue {
				answers.KnownSkills = append(answers.KnownSkills, skill.ID)
			}
		}
		if !answers.SkillsSet {
			current, err := currentProjectSkillSelection(answers.Root, opts.Replace)
			if err != nil {
				return answers, fmt.Errorf("%s %w", ui18n.T("init.skills.err.read_current"), err)
			}
			answers.Skills = current
			if catalogueErr == nil && len(current) == 0 && !projectManifestExists(answers.Root) && initSkillInCatalogue(catalogue, "official/securite-developpement") {
				answers.Skills = []string{"official/securite-developpement"}
				answers.SkillsSet = true
			}
		}
		if catalogueErr == nil {
			for {
				printInitProjectSkills(answers.Skills, catalogue, initSkillsStepTitle(opts))
				current := strings.Join(initSkillNames(answers.Skills), ",")
				if current == "" {
					current = ui18n.T("init.skills.none_label")
				}
				answer, ok := promptLine(in, ui18n.Tf("init.skills.prompt", map[string]any{
					"Count":   len(answers.Skills),
					"Current": current,
				}))
				if !ok {
					return answers, errInitNoAnswer
				}
				if strings.TrimSpace(answer) != "" {
					value := strings.TrimSpace(answer)
					if isClearSelectionValue(value) {
						answers.Skills = nil
						answers.SkillsSet = true
					} else {
						selected, err := parseInitSkillSelection(value)
						if err != nil {
							fmt.Println(ui18n.Tf("init.skills.retry", map[string]any{"Err": err}))
							continue
						}
						selected = append(selected, retainedInitSkillIDs(answers.Skills, initSkillOptions(catalogue))...)
						answers.Skills = selected
						answers.SkillsSet = true
					}
				}
				if len(answers.Skills) > 0 {
					break
				}
				proceed, err := confirmNoInitSkills(in)
				if err != nil {
					return answers, err
				}
				if proceed {
					answers.SkillsSet = true
					break
				}
			}
			// Skills absent from the catalogue cannot be resolved again:
			// record them so Plan preserves their existing pins verbatim.
			answers.RetainedSkills = retainedInitSkillIDs(answers.Skills, initSkillOptions(catalogue))
		} else {
			fmt.Println(ui18n.T("init.skills.catalogue_skipped"))
		}
	}
	if !opts.Set["skills-storage"] {
		localOnly := answers.SkillsLocalOnly
		if !answers.SkillsLocalOnlySet {
			if pc, err := codebox.DiscoverProject(answers.Root); err == nil {
				if manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(pc.Root)); err == nil {
					localOnly = manifest.SkillsLocalOnly
				}
			}
		}
		defaultStorage := ui18n.T("init.skills.storage.project_label")
		if localOnly {
			defaultStorage = ui18n.T("init.skills.storage.local_label")
		}
		fmt.Println(ui18n.T("init.skills.storage.title"))
		fmt.Println(ui18n.T("init.skills.storage.project_desc"))
		fmt.Println(ui18n.T("init.skills.storage.local_desc"))
		answer, ok := promptLine(in, ui18n.Tf("init.skills.storage.prompt", map[string]any{"Default": defaultStorage}))
		if !ok {
			return answers, errInitNoAnswer
		}
		answers.SkillsLocalOnly = localOnly
		if strings.TrimSpace(answer) != "" {
			switch strings.ToLower(strings.TrimSpace(answer)) {
			case "project", "with the project", "versioned", "projet", "avec le projet":
				answers.SkillsLocalOnly = false
			case "host", "local", "this host only", "on this host only", "local-only", "poste", "sur ce poste uniquement":
				answers.SkillsLocalOnly = true
			default:
				return answers, errors.New(ui18n.T("init.skills.storage.invalid"))
			}
		}
		answers.SkillsLocalOnlySet = true
	}
	if !opts.Set["mcps"] {
		fmt.Printf("\n%s\n", initMCPStepTitle(opts))
		fmt.Println(codebox.MCPStepIntro())
		current := append([]string(nil), answers.MCPConnectors...)
		haveManifest := false
		if !answers.MCPsSet {
			current = nil
			if pc, err := codebox.DiscoverProject(answers.Root); err == nil {
				if manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(pc.Root)); err == nil {
					current = manifest.MCPConnectors
					haveManifest = true
				}
			}
		}
		if len(current) == 0 && !haveManifest && !answers.MCPsSet {
			current = append([]string(nil), codebox.DefaultFreshMCPIDs...)
		}
		answers.MCPConnectors = append([]string(nil), current...)
		for {
			for _, choice := range codebox.MCPSelections() {
				marker := "[ ]"
				if containsString(current, choice.ID) {
					marker = "[x]"
				}
				fmt.Printf("  %s %-14s %s\n", marker, choice.ID, choice.Description)
			}
			currentLabel := strings.Join(current, ",")
			if currentLabel == "" {
				currentLabel = "none"
			}
			answer, ok := promptLine(in, ui18n.Tf("init.mcp.prompt", map[string]any{"Current": currentLabel}))
			if !ok {
				return answers, errInitNoAnswer
			}
			trimmed := strings.TrimSpace(answer)
			if trimmed == "" {
				break
			}
			if isClearSelectionValue(trimmed) {
				if !promptNoMCPConfirmation(in) {
					continue
				}
				answers.MCPsSet = true
				answers.MCPConnectors = nil
				current = nil
				break
			}
			var ids []string
			for _, id := range strings.Split(trimmed, ",") {
				ids = append(ids, strings.TrimSpace(id))
			}
			validated, err := codebox.ValidateMCPNewSelection(ids)
			if err != nil {
				fmt.Printf("  %s\n", err)
				continue
			}
			answers.MCPsSet = true
			answers.MCPConnectors = validated
			current = validated
			break
		}
		for _, id := range answers.MCPConnectors {
			if reason, removed := codebox.RemovedMCPReason(id); removed {
				fmt.Println(ui18n.Tf("init.mcp.removed_notice", map[string]any{"ID": id, "Reason": reason}))
			}
		}
		if codebox.HasBrowserMCPSelection(answers.MCPConnectors) {
			fmt.Println(codebox.BrowserDownloadNote())
		}
	}
	if !opts.Set["github"] {
		// The GitHub step verifies on this screen and renders one distinct
		// screen per situation (#169): an approved repo+token, a project not
		// linked to GitHub, a project with no stored token, or a token
		// without the needed rights. Nothing is decided here that the later
		// review could reject, so a refusal never throws away the other
		// answers (#155).
	githubStep:
		for {
			probe := githubInitProbeFn(answers.Root)
			switch {
			case !wizardRuntimeSupportsGitHubWorkflow(opts.registry(), answers.Runtime):
				// The Guest GitHub workflow requires a sealed workspace and proxy
				// secret transport. Offering approval otherwise would only fail at
				// the end, after every other answer (#155). Say so here instead.
				fmt.Println(gitHubRuntimeScreenWithRegistry(opts.registry(), answers.Runtime, initGitHubStepTitle(opts)))
				quit, err := gitHubContinueLoop(in)
				if err != nil {
					return answers, err
				}
				if quit {
					recordInitAbandon(answers.Root, "github")
					return answers, errors.New(ui18n.T("init.err.wizard_aborted"))
				}
				answers.GitHubWorkflow = false
				answers.GitHubRemote = codebox.GitHubRemote{}
				break githubStep
			case !probe.HasOrigin:
				answers.GitHubCase = 2
				fmt.Println(gitHubNoOriginScreen(initGitHubStepTitle(opts)))
				quit, err := gitHubContinueLoop(in)
				if err != nil {
					return answers, err
				}
				if quit {
					recordInitAbandon(answers.Root, "github")
					return answers, errors.New(ui18n.T("init.err.wizard_aborted"))
				}
				answers.GitHubWorkflow = false
				answers.GitHubRemote = codebox.GitHubRemote{}
				break githubStep
			case probe.TokenError != nil:
				answers.GitHubCase = 3
				// A locked or unavailable store must not be reported as "no
				// token yet": the remedy is to unlock it, not to add a token.
				// GitHub stays optional, so this is a screen with a way out
				// rather than an abort of the whole wizard.
				fmt.Println(gitHubStoreErrorScreen(probe.TokenError, initGitHubStepTitle(opts)))
				quit, err := gitHubContinueLoop(in)
				if err != nil {
					return answers, err
				}
				if quit {
					recordInitAbandon(answers.Root, "github")
					return answers, errors.New(ui18n.T("init.err.wizard_aborted"))
				}
				answers.GitHubWorkflow = false
				answers.GitHubRemote = codebox.GitHubRemote{}
				break githubStep
			case !probe.HasToken:
				answers.GitHubCase = 3
				fmt.Println(gitHubNoTokenScreen(probe, initGitHubStepTitle(opts)))
				addNow, err := gitHubTokenLoop(in)
				if err != nil {
					return answers, err
				}
				if addNow {
					stored, _, _, err := githubTokenStage(context.Background(), initGitHubAddWizard(), in)
					if err != nil {
						return answers, err
					}
					if stored {
						continue
					}
				}
				answers.GitHubWorkflow = false
				answers.GitHubRemote = codebox.GitHubRemote{}
				break githubStep
			case probe.Rights == codebox.GitHubRepoRightsOK:
				answers.GitHubCase = 1
				fmt.Println(gitHubApprovedScreen(probe, initGitHubStepTitle(opts)))
				yes, err := gitHubYesDefault(in)
				if err != nil {
					return answers, err
				}
				answers.GitHubRemote = probe.Remote
				answers.GitHubWorkflow = yes
				break githubStep
			default:
				answers.GitHubCase = 4
				fmt.Println(gitHubInsufficientScreen(probe, initGitHubStepTitle(opts)))
				reverify, err := gitHubRightsLoop(in)
				if err != nil {
					return answers, err
				}
				if reverify {
					continue
				}
				answers.GitHubWorkflow = false
				answers.GitHubRemote = codebox.GitHubRemote{}
				break githubStep
			}
		}
	}
	return answers, nil
}

// askInitAdvancedLine is the line-wizard half of the expert settings screen
// (#333): isolation and guest resources, opened with --advanced. A bad value
// re-asks the question instead of aborting, so a typo never loses the answers
// already given. Blank keeps the current value; `default` resets to the
// built-in default.
func askInitAdvancedLine(in *bufio.Reader, opts initOptions, answers codebox.InitAnswers) (codebox.InitAnswers, error) {
	reg := opts.registry()
	fmt.Println()
	fmt.Println(ui18n.T("init.advanced.title"))
	fmt.Println(ui18n.T("init.advanced.intro"))

	if !opts.Set["isolation"] {
		fmt.Println()
		fmt.Println(ui18n.T("init.advanced.isolation.title"))
		fmt.Println(ui18n.T("init.advanced.isolation.full_desc"))
		fmt.Println(ui18n.T("init.advanced.isolation.partial_desc"))
		current := answers.Isolation
		if current == "" {
			current = codebox.IsolationFull
		}
		for {
			answer, ok := promptLine(in, ui18n.Tf("init.advanced.isolation.prompt", map[string]any{"Current": isolationDisplayName(current)}))
			if !ok {
				return answers, errInitNoAnswer
			}
			if strings.TrimSpace(answer) == "" {
				break
			}
			switch strings.ToLower(strings.TrimSpace(answer)) {
			case "default", "défaut", "defaut":
				answers.Isolation = codebox.IsolationFull
			case "full", "complet":
				answers.Isolation = codebox.IsolationFull
			case "partial", "partiel", "backend":
				if err := wizardValidateIsolationChoice(reg, "backend", answers); err != nil {
					fmt.Printf("  %v\n", err)
					continue
				}
				answers.Isolation = codebox.IsolationBackend
			default:
				fmt.Println(ui18n.T("init.advanced.isolation.invalid"))
				continue
			}
			break
		}
	}

	if !opts.Set["cpus"] {
		for {
			answer, ok := promptLine(in, ui18n.Tf("init.advanced.cpus.prompt", map[string]any{
				"Current": resolvedOrDefault(answers.CPUs, codebox.RecommendedDefaultGuestCPUs(opts.hostCPUs)),
				"Max":     opts.maxCPUs,
			}))
			trimmed := strings.TrimSpace(answer)
			if !ok {
				return answers, errInitNoAnswer
			}
			if trimmed == "" {
				break
			}
			if isDefaultInput(trimmed) {
				answers.CPUs = 0
				break
			}
			n, convErr := strconv.Atoi(trimmed)
			if convErr != nil {
				fmt.Println(ui18n.T("init.advanced.cpus.not_integer"))
				continue
			}
			if n < 1 {
				fmt.Println(ui18n.T("init.advanced.cpus.min"))
				continue
			}
			if n > opts.maxCPUs {
				fmt.Println(ui18n.Tp("init.advanced.cpus.max", opts.maxCPUs, nil))
				continue
			}
			answers.CPUs = n
			break
		}
	}

	if !opts.Set["memory-mb"] {
		for {
			answer, ok := promptLine(in, ui18n.Tf("init.advanced.memory.prompt", map[string]any{
				"Current": codebox.FormatMemorySize(resolvedOrDefault(answers.MemoryMB, codebox.RecommendedDefaultGuestMemoryMB(opts.hostMemoryMB))),
			}))
			trimmed := strings.TrimSpace(answer)
			if !ok {
				return answers, errInitNoAnswer
			}
			if trimmed == "" {
				break
			}
			if isDefaultInput(trimmed) {
				answers.MemoryMB = 0
				break
			}
			n, convErr := codebox.ParseMemorySize(trimmed)
			if convErr != nil {
				fmt.Println(ui18n.T("init.advanced.memory.invalid_format"))
				continue
			}
			if n < 1 {
				fmt.Println(ui18n.T("init.advanced.memory.min"))
				continue
			}
			if n > opts.maxMemoryMB {
				fmt.Println(ui18n.Tf("init.advanced.memory.max", map[string]any{"Max": codebox.FormatMemorySize(opts.maxMemoryMB)}))
				continue
			}
			answers.MemoryMB = n
			break
		}
	}

	if notice := wizardRuntimeNotice(context.Background(), reg, effectiveInitRuntimeWithRegistry(reg, answers)); notice != "" {
		fmt.Println(notice)
	}
	if !opts.Set["model"] {
		for {
			answer, ok := promptLine(in, ui18n.Tf("init.advanced.model.prompt", map[string]any{"Current": initModelDisplayName(answers.Model)}))
			if !ok {
				return answers, errInitNoAnswer
			}
			if strings.TrimSpace(answer) == "" {
				break
			}
			warning, err := validateInitModelInputForProvidersWithRegistry(initCatalogueContext(opts), reg, answers.Root, answers.Providers, answer, effectiveInitHarnessWithRegistry(reg, answers))
			if err != nil {
				fmt.Printf("  %s\n", err)
				continue
			}
			answers.Model = normalizeInitModelInput(answer)
			if warning != "" {
				fmt.Println("  " + warning)
			}
			break
		}
	}
	return answers, nil
}

// isolationDisplayName renders the isolation mode in the wizard's wording.
func isolationDisplayName(iso codebox.Isolation) string {
	if iso == codebox.IsolationBackend {
		return ui18n.T("init.isolation.partial")
	}
	return ui18n.T("init.isolation.full")
}

// promptNoMCPConfirmation asks the zero-selection confirmation and returns
// true when the user keeps an empty MCP set. It reads through the wizard's
// own buffered reader: wrapping `in` in a fresh bufio.Reader here would
// prefetch and discard the answers queued behind this one.
func promptNoMCPConfirmation(in *bufio.Reader) bool {
	fmt.Print(ui18n.T("init.mcp.confirm_none"))
	answer, err := in.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	answer = strings.TrimSpace(strings.ToLower(answer))
	return answer == "" || answer == "o" || answer == "oui" || answer == "y" || answer == "yes"
}

func printProjectSkills(skills []codebox.ProjectSkill) {
	for _, skill := range skills {
		label := skill.ID
		if skill.Experimental {
			label += " [experimental]"
		}
		desc := strings.Join(strings.Fields(skill.Description), " ")
		fmt.Println(truncateLine(fmt.Sprintf("  %-36s %s", label, desc), 78))
	}
}

func printInitProjectSkills(selected []string, catalogue []codebox.ProjectSkill, stepPrefix string) {
	selectedSet := make(map[string]bool, len(selected))
	for _, id := range selected {
		selectedSet[id] = true
	}
	fmt.Println("\n" + initSkillsTitle(len(selected), stepPrefix))
	fmt.Println(ui18n.T("init.skills.intro_line1"))
	fmt.Println(ui18n.T("init.skills.intro_line2"))
	for _, id := range initSkillOrder {
		check := " "
		if selectedSet[id] {
			check = "x"
		}
		name := strings.TrimPrefix(id, "official/")
		desc := initSkillDescription(id)
		line := fmt.Sprintf("  [%s] %s %s", check, name, desc)
		if ansi.StringWidth(line) > 80 {
			fmt.Printf("  [%s] %s\n      %s\n", check, name, desc)
		} else {
			fmt.Println(line)
		}
	}
	fmt.Println(ui18n.T("init.skills.input_hint"))
	fmt.Println(initSkillsCountLabel(len(selected)))
	retained := retainedInitSkillIDs(selected, initSkillOptions(catalogue))
	if len(retained) > 0 {
		fmt.Println(ui18n.Tf("init.skills.retained_note", map[string]any{"Skills": strings.Join(initSkillNames(retained), ", ")}))
	}
}

func initSkillsCountLabel(count int) string {
	return ui18n.Tp("init.skills.count", count, nil)
}

func initSkillNames(ids []string) []string {
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		if strings.HasPrefix(id, "official/") {
			names = append(names, strings.TrimPrefix(id, "official/"))
		} else {
			names = append(names, id)
		}
	}
	return names
}

func parseInitSkillSelection(input string) ([]string, error) {
	byName := make(map[string]string, len(initSkillOrder))
	for _, id := range initSkillOrder {
		byName[strings.TrimPrefix(id, "official/")] = id
		byName[id] = id
	}
	var selected []string
	seen := make(map[string]bool)
	for _, name := range strings.Split(input, ",") {
		name = strings.TrimSpace(name)
		id, ok := byName[name]
		if !ok {
			return nil, errors.New(ui18n.Tf("init.skills.err.unknown", map[string]any{"Name": name}))
		}
		if !seen[id] {
			selected = append(selected, id)
			seen[id] = true
		}
	}
	return selected, nil
}

func confirmNoInitSkills(in *bufio.Reader) (bool, error) {
	fmt.Println(ui18n.T("init.skills.confirm_none"))
	answer, ok := promptLine(in, "  ")
	if !ok {
		return false, errors.New(ui18n.T("init.skills.err.no_confirm_answer"))
	}
	answer = strings.TrimSpace(answer)
	return answer == "" || strings.EqualFold(answer, "o") || strings.EqualFold(answer, "oui") || strings.EqualFold(answer, "y") || strings.EqualFold(answer, "yes"), nil
}

func projectManifestExists(root string) bool {
	pc, err := codebox.DiscoverProject(root)
	if err != nil {
		return false
	}
	_, err = codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(pc.Root))
	return err == nil
}

// truncateLine caps the composed line at n terminal cells, so one catalogue
// entry never wraps on an 80-column terminal. Width is measured in display
// cells (a CJK or emoji rune occupies two), and truncation stays on rune
// boundaries, so wide characters are never split mid-sequence.
func truncateLine(s string, n int) string {
	if ansi.StringWidth(s) <= n {
		return s
	}
	var b strings.Builder
	width := 0
	for _, r := range s {
		w := runewidth.RuneWidth(r)
		if width+w > n-1 {
			break
		}
		b.WriteRune(r)
		width += w
	}
	b.WriteString("…")
	return b.String()
}

// The GitHub step (3.9) renders one distinct screen per situation and
// verifies on that screen, never after the recap (#169). The screen text is
// the approved copy from the wizard epic; the input helpers keep an invalid
// answer on the same screen instead of throwing the run away.

func gitHubRepoDisplay(r codebox.GitHubRemote) string {
	if r.Repo == "" {
		return ""
	}
	return "github.com/" + r.Repo
}

// gitHubAccountLabel names the account the verified token authenticates as.
// The name is what makes the check verifiable by the reader. When GitHub did
// not report it, the rights are still verified, so say that rather than
// rendering an empty "account ,". Both UIs share this so they cannot drift.
func gitHubAccountLabel(p codebox.GitHubProjectStatus) string {
	if p.Login == "" {
		return ui18n.T("init.github.account.token_accepted")
	}
	return ui18n.Tf("init.github.account.login", map[string]any{"Login": p.Login})
}

func gitHubApprovedScreen(p codebox.GitHubProjectStatus, title string) string {
	return ui18n.Tf("init.github.screen.approved", map[string]any{
		"Title":   title,
		"Repo":    gitHubRepoDisplay(p.Remote),
		"Account": gitHubAccountLabel(p),
	})
}

func gitHubStoreErrorScreen(err error, title string) string {
	return ui18n.Tf("init.github.screen.store_error", map[string]any{
		"Title": title,
		"Err":   err,
	})
}

func gitHubNoOriginScreen(title string) string {
	return ui18n.Tf("init.github.screen.no_origin", map[string]any{
		"Title": title,
	})
}

// gitHubAvailableForRuntime reports whether the chosen runtime supports the
// GitHub workflow (sealed workspace plus proxy secret transport).
func gitHubAvailableForRuntime(runtime codebox.Runtime) bool {
	return wizardRuntimeSupportsGitHubWorkflow(nil, runtime)
}

func gitHubRuntimeScreen(runtime codebox.Runtime, title string) string {
	return gitHubRuntimeScreenWithRegistry(nil, runtime, title)
}

func gitHubRuntimeScreenWithRegistry(reg *plugins.Registry, runtime codebox.Runtime, title string) string {
	name := string(runtime)
	if name == "" {
		name = string(wizardDefaultRuntime(reg))
	}
	if runtime != "" && runtime != codebox.RuntimeAgentVM {
		return ui18n.Tf("init.github.screen.runtime_unsupported", map[string]any{
			"Title":   title,
			"Runtime": wizardRuntimeDisplayName(reg, runtime),
		})
	}
	return ui18n.Tf("init.github.screen.runtime_agent_vm", map[string]any{
		"Title":   title,
		"Runtime": name,
	})
}

func gitHubNoTokenScreen(p codebox.GitHubProjectStatus, title string) string {
	return ui18n.Tf("init.github.screen.no_token", map[string]any{
		"Title": title,
		"Repo":  gitHubRepoDisplay(p.Remote),
	})
}

func gitHubInsufficientScreen(p codebox.GitHubProjectStatus, title string) string {
	return ui18n.Tf("init.github.screen.insufficient", map[string]any{
		"Title":  title,
		"Repo":   gitHubRepoDisplay(p.Remote),
		"Reason": gitHubRightsMessage(p),
	})
}

func gitHubRightsMessage(p codebox.GitHubProjectStatus) string {
	switch p.Rights {
	case codebox.GitHubRepoRightsNoAccess:
		return ui18n.Tf("init.github.rights.no_access", map[string]any{"Repo": p.Remote.Repo})
	case codebox.GitHubRepoRightsInsufficient:
		return ui18n.T("init.github.rights.insufficient")
	case codebox.GitHubRepoRightsSSO:
		owner := p.Remote.Repo
		if parts := strings.SplitN(owner, "/", 2); len(parts) == 2 {
			owner = parts[0]
		}
		return ui18n.Tf("init.github.rights.sso", map[string]any{"Owner": owner})
	case codebox.GitHubRepoRightsOrgPending:
		owner := p.Remote.Repo
		if parts := strings.SplitN(owner, "/", 2); len(parts) == 2 {
			owner = parts[0]
		}
		return ui18n.Tf("init.github.rights.org_pending", map[string]any{"Owner": owner})
	case codebox.GitHubRepoRightsInvalid:
		return ui18n.T("init.github.rights.invalid")
	default:
		return ui18n.T("init.github.rights.unknown")
	}
}

// gitHubYesDefault reads the case-1 (Y/n) answer. Enter defaults to yes;
// only an explicit no/non declines.
func gitHubYesDefault(in *bufio.Reader) (bool, error) {
	for {
		// The screen above already ends with the question and its (Y/n)
		// hint, so the prompt stays empty rather than asking twice.
		answer, ok := promptLine(in, "")
		if !ok {
			return false, errors.New(ui18n.T("init.github.err.no_answer"))
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "", "o", "oui", "y", "yes":
			return true, nil
		case "n", "non", "no":
			return false, nil
		default:
			fmt.Println(ui18n.T("init.github.err.unrecognized_yn"))
		}
	}
}

// gitHubContinueLoop reads the case-2 choice. It reports true when the user
// chooses to quit init. Enter defaults to Continue.
func gitHubContinueLoop(in *bufio.Reader) (bool, error) {
	for {
		answer, ok := promptLine(in, ui18n.T("init.github.prompt.no_origin"))
		if !ok {
			return false, errors.New(ui18n.T("init.github.err.no_answer"))
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "", "c", "continue", "continue without github", "continuer", "continuer sans github":
			return false, nil
		case "q", "quit", "quitter":
			return true, nil
		default:
			fmt.Println(ui18n.T("init.github.err.unrecognized_continue"))
		}
	}
}

// gitHubTokenLoop reads the case-3 choice. It reports true when the user
// wants to add a token now. Enter defaults to Later.
func gitHubTokenLoop(in *bufio.Reader) (bool, error) {
	for {
		answer, ok := promptLine(in, ui18n.T("init.github.prompt.no_token"))
		if !ok {
			return false, errors.New(ui18n.T("init.github.err.no_answer"))
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "", "l", "later", "p", "plus tard":
			return false, nil
		case "a", "add", "add a token now", "add token now", "ajouter", "ajouter un token maintenant", "ajouter un jeton maintenant":
			return true, nil
		default:
			fmt.Println(ui18n.T("init.github.err.unrecognized_token"))
		}
	}
}

// gitHubRightsLoop reads the case-4 choice. It reports true when the user
// wants to re-verify. Enter defaults to Continue without GitHub.
func gitHubRightsLoop(in *bufio.Reader) (bool, error) {
	for {
		answer, ok := promptLine(in, ui18n.T("init.github.prompt.rights"))
		if !ok {
			return false, errors.New(ui18n.T("init.github.err.no_answer"))
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "r", "recheck", "re-check", "reverify", "re-verify", "revérifier", "reverifier":
			return true, nil
		case "", "c", "continue", "continue without github", "continuer", "continuer sans github":
			return false, nil
		default:
			fmt.Println(ui18n.T("init.github.err.unrecognized_rights"))
		}
	}
}

// initGitHubAddWizard builds a minimal setup wizard for the "Add a token now"
// branch of the case-3 screen. It reuses setup's own token stage, so the add
// flow and its validation are identical to setup's (cf. 3.4). StateDir is
// required to record which store received the token; SkipJournal keeps
// standalone `init` from writing a setup-journal.json that nothing later
// clears (#509).
func initGitHubAddWizard() codebox.SetupWizard {
	stateDir := codebox.DefaultStateDir()
	return codebox.SetupWizard{
		FS:          codebox.DefaultFS,
		StateDir:    stateDir,
		SkipJournal: true,
		Store: func(ctx context.Context) (codebox.SetupStore, error) {
			return authStore(initGitHubUsesFallbackStore(ctx, stateDir))
		},
		ValidateGitHub: githubTokenProbeFn,
	}
}

// initGitHubUsesFallbackStore returns true only when the host already has an
// explicit prior consent to the file credential store (setup journal, recorded
// store entry, or an existing file store on a host with no native keychain).
func initGitHubUsesFallbackStore(ctx context.Context, stateDir string) bool {
	if j, err := codebox.ReadSetupJournal(codebox.DefaultFS, stateDir); err == nil && j.StoreKind == "file" {
		return true
	}
	if codebox.RecordedCredentialStoreForKind(stateDir, codebox.CredentialGithub) == "file" {
		return true
	}
	if codebox.DefaultCredentialStore() == nil {
		if fs, err := codebox.NewFileCredentialStore(); err == nil && fs.Verify(ctx) == nil {
			return true
		}
	}
	return false
}

// githubInitProbeFn classifies the project's GitHub situation for the init
// screen (origin present, token present, and what the token may do). Tests
// replace this seam to drive each of the four situations without a network or
// a real credential store.
var githubInitProbeFn = func(root string) codebox.GitHubProjectStatus {
	return codebox.ProbeGitHubForProject(context.Background(), root, nil)
}

// githubInitPreflightFn resolves the stored token and the host origin before
// the project manifest is written. Tests replace this seam so they do not
// inherit a real keychain or repository remote.
var githubInitPreflightFn = func(root string) (codebox.GitHubRemote, error) {
	if _, err := codebox.ReadStoredCredential(context.Background(), codebox.CredentialGithub); err != nil {
		return codebox.GitHubRemote{}, fmt.Errorf("%s %w", ui18n.T("init.github.err.preflight_credential"), err)
	}
	remote, err := codebox.GitHubOriginForProject(context.Background(), root)
	if err != nil {
		return codebox.GitHubRemote{}, fmt.Errorf("%s %w", ui18n.T("init.github.err.preflight_origin"), err)
	}
	return remote, nil
}

func approveGitHubForProject(root string) error {
	pc, err := codebox.DiscoverProject(root)
	if err != nil {
		return err
	}
	path := codebox.BindingApprovalsPath(codebox.DefaultStateDir(), pc.InstanceName())
	return codebox.ApproveBinding(codebox.DefaultFS, path, codebox.CredentialGithub)
}

var approveGitHubForProjectFn = approveGitHubForProject
var revokeMCPBindingFn = func(ctx context.Context, instance string, kind codebox.CredentialKind) (bool, bool, error) {
	return revokeInstanceBindingWithInvocation(ctx, InvocationContext{}, instance, kind)
}
var mcpBindingStateDirFn = codebox.DefaultStateDir

// resolvedOrDefault renders the value a reader can reason about: what will
// actually be used, rather than a zero meaning "unset".
func resolvedOrDefault(value, fallback int) int {
	if value <= 0 {
		return fallback
	}
	return value
}

// catalogueModelWarning validates a model against the P10 catalogue through the
// same cache the other commands use. An unreachable catalogue is a warning, not
// a refusal: the model is still recorded and 'codebox models' re-checks it.
// catalogueModelWarningFn overrides the catalogue validator in tests so a flow
// test never needs an OpenAI-compatible credential or network access. Nil in
// production so validateCatalogueModelForInit can honor answers.Providers and
// credential-store scope.
var catalogueModelWarningFn func(projectRoot, model string) (string, error)

// catalogueModelFetchFn is the network seam for the real validator. Tests
// replace it with an httptest endpoint, leaving alias translation and
// chat-type validation under test rather than stubbing the whole validator.
var catalogueModelFetchFn = codebox.FetchCatalogue

// catalogueModelAPIKeyFn seals the legacy single-argument credential seam used
// by tests without consulting a host keychain. Nil in production so
// catalogueModelProviderKeyFn resolves the exact target provider instance.
var catalogueModelAPIKeyFn func(projectRoot string) (string, error)

// catalogueModelProviderKeyFn resolves the credential for the specific
// OpenAI-compatible provider instance whose catalogue is being checked.
var catalogueModelProviderKeyFn = resolveCatalogueProviderKeyAt

func initCatalogueContext(opts initOptions) context.Context {
	ctx := context.Background()
	if opts.Invocation != nil {
		inv := *opts.Invocation
		if strings.TrimSpace(opts.CredentialStore) != "" {
			if merged, err := inv.WithCredentialStore(opts.CredentialStore, false); err == nil {
				inv = merged
			}
		}
		if resolved, err := inv.ResolveCredentialStore(); err == nil {
			return resolved.Context(ctx)
		}
		return inv.Context(ctx)
	}
	if strings.TrimSpace(opts.CredentialStore) != "" {
		if storeScope, err := resolveLaunchCredentialStore(nil, opts.CredentialStore); err == nil && storeScope != "" {
			ctx = withCredentialStoreScope(ctx, storeScope)
		}
	}
	return ctx
}

func resolveCatalogueProviderKeyAt(ctx context.Context, projectRoot string, provider codebox.InferenceProvider) (string, error) {
	if storeScope, ok := credentialStoreScopeFromContext(ctx); ok && storeScope != "" {
		return resolveProviderKeyForCatalogueAtWithStore(projectRoot, provider, storeScope)
	}
	return resolveProviderKeyForCatalogueAt(projectRoot, provider)
}

func resolveCatalogueModelAPIKey(ctx context.Context, projectRoot string, provider codebox.InferenceProvider) (string, error) {
	if catalogueModelAPIKeyFn != nil {
		return catalogueModelAPIKeyFn(projectRoot)
	}
	return catalogueModelProviderKeyFn(ctx, projectRoot, provider)
}

// resolveCatalogueProviderForModel maps a model reference to the configured
// OpenAI-compatible provider instance and the catalogue-local model ID (with
// the instance prefix removed). It returns ok=false when the model belongs to
// a non-OpenAI-compatible provider (built-in or custom instance).
func resolveCatalogueProviderForModel(providers []codebox.InferenceProvider, model string) (provider codebox.InferenceProvider, lookupID string, ok bool) {
	if ref, matched := core.ResolveModelRef(model, providerTargets(providers)); matched {
		if codebox.ProviderKind(ref.ProviderKind) != codebox.ProviderOpenAICompatible {
			return codebox.InferenceProvider{}, "", false
		}
		for _, p := range providers {
			if p.InstanceID() == ref.InstanceID {
				id := ref.ModelID
				if isDefaultOpenAICompatibleProvider(p) {
					id = canonicalOpenAICompatibleModelID(id)
				}
				return p, id, true
			}
		}
	}
	if builtin, isBuiltin := core.ParseBuiltinModelRef(model); isBuiltin {
		if codebox.ProviderKind(builtin.ProviderKind) != codebox.ProviderOpenAICompatible {
			return codebox.InferenceProvider{}, "", false
		}
		return defaultOpenAICompatibleProvider(), canonicalOpenAICompatibleModelID(builtin.ModelID), true
	}
	if prefix, rest, hasSlash := strings.Cut(strings.TrimSpace(model), "/"); hasSlash && rest == "" && core.IsBuiltinProviderKind(prefix) {
		if codebox.ProviderKind(prefix) != codebox.ProviderOpenAICompatible {
			return codebox.InferenceProvider{}, "", false
		}
		return defaultOpenAICompatibleProvider(), "", true
	}
	for _, p := range providers {
		if p.Kind == codebox.ProviderOpenAICompatible {
			return p, model, true
		}
	}
	return defaultOpenAICompatibleProvider(), canonicalOpenAICompatibleModelID(model), true
}

func validateCatalogueModelForInit(ctx context.Context, projectRoot string, providerSettings []codebox.ProviderSettings, model string) (string, error) {
	if catalogueModelWarningFn != nil {
		return catalogueModelWarningFn(projectRoot, model)
	}
	if len(providerSettings) > 0 {
		return catalogueModelWarningForProviders(ctx, projectRoot, providerSettings, model)
	}
	return catalogueModelWarningForRootWithContext(ctx, projectRoot, model)
}

func catalogueModelWarningForRoot(projectRoot, model string) (string, error) {
	return catalogueModelWarningForRootWithContext(context.Background(), projectRoot, model)
}

func catalogueModelWarningForRootWithContext(ctx context.Context, projectRoot, model string) (string, error) {
	var settings []codebox.ProviderSettings
	if resolvedSettings, err := resolveProviderSettingsAt(projectRoot); err == nil {
		settings = resolvedSettings
	}
	return catalogueModelWarningForProviders(ctx, projectRoot, settings, model)
}

func catalogueModelWarningForProviders(ctx context.Context, projectRoot string, providerSettings []codebox.ProviderSettings, model string) (string, error) {
	var providers []codebox.InferenceProvider
	if len(providerSettings) > 0 {
		if resolved, err := resolveWizardProviders(wizardRegistryFromContext(ctx), providerSettings); err == nil {
			providers = resolved
		}
	}
	target, lookupID, ok := resolveCatalogueProviderForModel(providers, model)
	if !ok {
		// This validator checks the OpenAI-compatible catalogue. Other
		// platforms validate models against their own catalogues.
		return "", nil
	}
	apiKey, err := resolveCatalogueModelAPIKey(ctx, projectRoot, target)
	if err != nil {
		return ui18n.T("init.model.warn.no_credential"), nil
	}
	catalogueURL := target.CatalogueURL
	if catalogueURL == "" {
		catalogueURL = codebox.DefaultOpenAICompatibleCatalogueURL()
	}
	var catalogue codebox.Catalogue
	if isDefaultOpenAICompatibleProvider(target) {
		cache := codebox.CatalogueCache{
			FS:  codebox.DefaultFS,
			Dir: codebox.DefaultStateDir(),
			Fetch: func(ctx context.Context) (codebox.Catalogue, error) {
				return catalogueModelFetchFn(ctx, nil, apiKey, catalogueURL)
			},
		}
		catalogue, _, err = cache.Load(ctx)
	} else {
		catalogue, err = catalogueModelFetchFn(ctx, nil, apiKey, catalogueURL)
	}
	if err != nil {
		return ui18n.T("init.model.warn.catalogue_unreachable"), nil
	}
	found, ok := catalogue.Find(lookupID)
	if !ok {
		// A listed miss is the user's answer being wrong, not a validation
		// outage: stop so the answer can change.
		return "", errors.New(ui18n.Tf("init.model.err.not_in_catalogue", map[string]any{"Model": model}))
	}
	if found.Type != "" {
		chat := false
		for _, candidate := range catalogue.TextGenerationModels() {
			if candidate.ID == found.ID {
				chat = true
				break
			}
		}
		if !chat {
			return "", errors.New(ui18n.Tf("init.model.err.not_chat_model", map[string]any{"Model": model}))
		}
	}
	return "", nil
}

// initUsage is the init-specific help, kept next to the flags it documents so
// the two cannot drift.
func initUsage() {
	fmt.Println(ui18n.T("init.usage"))
}

// isLaunchAction reports whether an action builds a guest, which is what makes
// the project configuration relevant.
func isLaunchAction(action string) bool {
	switch action {
	case "attach", "start", "restart", "recreate", "acp":
		return true
	default:
		return false
	}
}

// offerProjectInit runs the project setup when the launch is about to happen
// with no project configuration at all.
//
// The point is not to nag: it is that a zero-flag launch would otherwise
// choose the runtime, the isolation, the model and the guest sizing silently,
// and the user would have no moment at which those choices were visible. With
// no terminal there is nobody to ask, so it fails and names the command that
// answers everything — never a prompt that cannot be answered.
//
// It returns configured=true when the launch may proceed (a configuration
// exists, or the offer was accepted and written).
func offerProjectInit(projectRoot string, parsed parsedArgs) (configured bool, code int, err error) {
	return offerProjectInitWithReader(projectRoot, parsed, nil, isTTY())
}

func offerProjectInitWithInvocation(inv InvocationContext, projectRoot string, parsed parsedArgs) (configured bool, code int, err error) {
	return offerProjectInitWithInvocationAndReader(&inv, projectRoot, parsed, nil, isTTY())
}

// offerProjectInitWithReader is the testable core: the reader and the TTY
// verdict are supplied so the offer can be exercised without a terminal.
func offerProjectInitWithReader(projectRoot string, parsed parsedArgs, given *bufio.Reader, tty bool) (configured bool, code int, err error) {
	return offerProjectInitWithInvocationAndReader(nil, projectRoot, parsed, given, tty)
}

func offerProjectInitWithInvocationAndReader(inv *InvocationContext, projectRoot string, parsed parsedArgs, given *bufio.Reader, tty bool) (configured bool, code int, err error) {
	if _, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectRoot)); err == nil {
		return true, 0, nil
	} else if !os.IsNotExist(err) {
		// A present-but-unreadable manifest must not be silently replaced —
		// and it must not be silently ignored either. The launch readers
		// tolerate a broken manifest (so a read-only command keeps working),
		// which means nothing downstream will say so: this is the one place
		// holding the error, so it has to say it.
		fmt.Fprintln(os.Stderr, ui18n.Tf("init.offer.warn_unreadable_manifest", map[string]any{
			"Path": codebox.ProjectManifestPath(projectRoot),
			"Err":  err,
		}))
		return true, 0, nil
	}
	// An explicit flag or CODEBOX_* variable means the caller already made the
	// choices this offer would collect, so there is nothing to ask about.
	// The environment counts: `CODEBOX_RUNTIME=agent-vm codebox start` in CI is
	// a caller who has answered, and prompting someone who cannot answer would
	// turn a working launch into a failure. An empty exported value is not a
	// choice (it selects nothing), which mirrors how isolation resolution treats
	// it.
	if parsed.runtime != "" || parsed.agent != "" || parsed.isolation != "" ||
		strings.TrimSpace(os.Getenv(core.EnvRuntime)) != "" ||
		strings.TrimSpace(os.Getenv(core.EnvAgent)) != "" ||
		strings.TrimSpace(os.Getenv(core.EnvIsolation)) != "" {
		return true, 0, nil
	}
	if !tty {
		return false, 1, errors.New(ui18n.Tf("init.offer.err_no_tty", map[string]any{
			"Path": codebox.ProjectManifestPath(projectRoot),
			"Root": projectRoot,
		}))
	}
	if given == nil && !stdoutIsTTY() {
		return false, 1, errors.New(ui18n.Tf("init.offer.err_stdout_not_tty", map[string]any{"DevNull": os.DevNull}))
	}

	in := given
	if in == nil {
		in = bufio.NewReader(os.Stdin)
	}
	opts := initOptions{
		Root:            projectRoot,
		FromLaunch:      true,
		CredentialStore: parsed.credentialStore,
		Invocation:      inv,
		Set:             map[string]bool{"root": true},
	}
	if parsed.credentialStore != "" {
		opts.Set["credential-store"] = true
	}
	code, err = combinedFirstRunFn(opts, in)
	if err != nil || code != 0 {
		return false, code, err
	}
	return true, 0, nil
}
