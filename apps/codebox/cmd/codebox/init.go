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
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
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
		return 1, fmt.Errorf("la configuration sans terminal n'accepte pas de réponses sur stdin ; fournissez les options nécessaires et --yes pour appliquer")
	}
	if tty && !opts.Yes && !initStdoutTTYFn() {
		return 1, fmt.Errorf("la configuration interactive exige que la sortie standard soit un terminal ; elle est redirigée ou pointe vers %s", os.DevNull)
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
					fmt.Println("Configuration conservée ; rien n'a été modifié.")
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
	desc := fmt.Sprintf("Ce projet est déjà configuré (%s).\nVos choix actuels seront pré-remplis.", manifestPath)
	if wizardHuhFn() {
		return huhConfirm("Remplacer la configuration ?", desc, true)
	}
	fmt.Fprintln(os.Stderr, desc)
	fmt.Fprint(os.Stderr, "Remplacer la configuration ? (O/n) ")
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
		proceed, herr := huhConfirm("Lancer 'codebox setup' d'abord ?", "La configuration initiale du poste n'a pas encore été faite.", true)
		if herr != nil || !proceed {
			fmt.Println("Vous pourrez lancer 'codebox setup' avant de configurer ce projet.")
			return false, 0, nil
		}
	} else {
		answer, ok := promptLine(in, "La configuration initiale n'a pas été faite. Lancer 'codebox setup' d'abord ? [O/n] : ")
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "n", "non", "no":
			fmt.Println("Vous pourrez lancer 'codebox setup' avant de configurer ce projet.")
			return false, 0, nil
		}
		if !ok {
			fmt.Println("Vous pourrez lancer 'codebox setup' avant de configurer ce projet.")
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
	fmt.Printf(`Configuration du projet : %s
Dossier : %s

codebox va préparer une sandbox pour ce projet.
Microsandbox (recommandé) travaille sur une copie filtrée : vos fichiers .env
et les fichiers ignorés par git ne sont pas copiés.

5 étapes :
  1. Agent : le moteur qui travaille dans la sandbox.
  2. Sandbox : le type d'environnement qui exécute l'agent.
  3. Skills (facultatif) : des savoir-faire pour l'agent (sécurité, accessibilité…).
  4. MCP (facultatif) : des services que l'agent peut interroger (data.gouv.fr, chrome-devtools…).
  5. GitHub (facultatif) : autoriser l'agent à proposer ses modifications sur ce repo.

Les réglages techniques (ressources, isolation…) ont des valeurs par défaut.
Les autres types de sandbox et le partage du dossier qu'ils impliquent
sont expliqués dans les réglages avancés.

La configuration est enregistrée à la fin de ces étapes, puis le projet démarre.
Appuyez sur Entrée pour commencer, ou sur Ctrl+C pour quitter.
`, project, root)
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
				return "", fmt.Errorf("%s exige une valeur", a)
			}
			// A following flag is not a value: `init --root --yes` must be
			// reported as a missing value rather than as a root named
			// "--yes", which would fail later as an incomprehensible path.
			if strings.HasPrefix(args[i+1], "-") {
				return "", fmt.Errorf("%s exige une valeur ; l'option %q a été fournie", a, args[i+1])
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
				return opts, fmt.Errorf("les options --skill et --clear-skills sont incompatibles")
			}
			opts.Skills = append(opts.Skills, v)
			opts.Set["skills"] = true
		case a == "--clear-skills":
			if opts.Set["skills"] {
				return opts, fmt.Errorf("les options --skill et --clear-skills sont incompatibles")
			}
			opts.Set["clear-skills"], opts.Set["skills"] = true, true
		case a == "--mcp":
			v, err := value()
			if err != nil {
				return opts, err
			}
			if opts.Set["clear-mcps"] {
				return opts, fmt.Errorf("les options --mcp et --clear-mcps sont incompatibles")
			}
			opts.MCPConnectors = append(opts.MCPConnectors, v)
			opts.Set["mcps"] = true
		case a == "--clear-mcps":
			if opts.Set["mcps"] {
				return opts, fmt.Errorf("les options --mcp et --clear-mcps sont incompatibles")
			}
			opts.Set["clear-mcps"], opts.Set["mcps"] = true, true
		case a == "--local-only-skills" || a == "--versioned-skills":
			if opts.Set["skills-storage"] {
				return opts, fmt.Errorf("choisissez un seul mode de stockage des skills")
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
					return opts, fmt.Errorf("--runtime exige une valeur")
				}
			}
			if opts.Set["runtime"] && opts.Runtime != v {
				return opts, fmt.Errorf("Sélectionnez exactement un runtime.")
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
					return opts, fmt.Errorf("--isolation exige une valeur")
				}
			}
			if opts.Set["isolation"] && opts.Isolation != v {
				return opts, fmt.Errorf("Sélectionnez exactement un niveau d'isolation.")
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
					return opts, fmt.Errorf("--credential-store exige un identifiant de plugin")
				}
			}
			if opts.Set["credential-store"] && opts.CredentialStore != v {
				return opts, fmt.Errorf("Sélectionnez exactement un magasin d'identifiants.")
			}
			opts.CredentialStore, opts.Set["credential-store"] = v, true
		case a == "--harness" || strings.HasPrefix(a, "--harness="):
			return opts, fmt.Errorf("l'option --harness a été supprimée ; utilisez '--agent <id>'")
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
					return opts, fmt.Errorf("--agent exige une valeur")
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
				return opts, fmt.Errorf("Sélectionnez exactement un agent.")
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
				return opts, fmt.Errorf("--provider : %w", err)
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
				return opts, fmt.Errorf("--cpus exige un nombre entier, reçu %q", v)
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
			return opts, fmt.Errorf("option inconnue pour 'codebox init' : %q (voir 'codebox help')", a)
		}
	}
	return opts, nil
}

// initRun is the testable core: the reader and the TTY verdict are passed in,
// so the non-TTY contract can be exercised without a terminal.
// errInitNoAnswer is the cancellation signal for the interactive line wizard:
// a closed input is a refusal to answer, never consent to apply defaults.
var errInitNoAnswer = errors.New("aucune réponse ; rien n'a été enregistré")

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
		return 1, fmt.Errorf("aucun terminal disponible : indiquez le projet explicitement, par exemple 'codebox init --root <dir> --yes'.\n" +
			"Chaque question peut être répondue par une option : --runtime, --isolation, --model, --local-server, --cpus, --memory-mb, --credential-ref, --github, --skill, --clear-skills, --mcp, --clear-mcps, --local-only-skills, --versioned-skills, --replace, --yes")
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
					fmt.Fprintf(os.Stderr, "Attention : %v\n", err)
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
		return 1, fmt.Errorf("impossible de déterminer la capacité du poste en processeurs et en mémoire ; impossible d'appliquer la limite de ressources de la sandbox : %v", hostErr)
	}
	if hostResources.CPUs <= 0 || hostResources.MemoryMB <= 0 {
		return 1, fmt.Errorf("la détection des ressources du poste a renvoyé une capacité incomplète en processeurs ou en mémoire ; impossible d'appliquer la limite de ressources de la sandbox")
	}
	wizardHostResources = hostResources
	opts.hostCPUs = hostResources.CPUs
	opts.hostMemoryMB = hostResources.MemoryMB
	opts.maxCPUs = codebox.MaxGuestCPUs(hostResources.CPUs)
	opts.maxMemoryMB = codebox.MaxGuestMemoryMB(hostResources.MemoryMB)
	if opts.maxCPUs < 1 {
		return 1, fmt.Errorf("la détection des ressources du poste n'a trouvé aucun processeur logique à allouer à la sandbox")
	}
	if opts.maxMemoryMB < 1 {
		return 1, fmt.Errorf("la mémoire du poste est trop faible pour allouer de la mémoire à la sandbox")
	}
	if opts.Set["cpus"] && opts.CPUs > opts.maxCPUs {
		return 2, fmt.Errorf("--cpus %d dépasse la capacité détectée du poste : %d processeurs logiques", opts.CPUs, opts.maxCPUs)
	}
	if opts.Set["memory-mb"] && opts.MemoryMB > opts.maxMemoryMB {
		return 2, fmt.Errorf("--memory-mb %s dépasse la capacité détectée du poste : %s", codebox.FormatMemorySize(opts.MemoryMB), codebox.FormatMemorySize(opts.maxMemoryMB))
	}
	if !opts.Set["cpus"] && opts.maxCPUs == 1 {
		if answers.CPUs > opts.maxCPUs {
			answers.CPUs = 0
		}
		if tty && !opts.Yes {
			fmt.Println("Un seul processeur complet est disponible pour la sandbox ; 1 processeur a été sélectionné automatiquement.")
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
				fmt.Printf("\nUn réglage du projet doit être corrigé avant l'application : %v\n", repairErr)
				askQuestions = false
				if field == "runtime" {
					// An invalid runtime goes back to the VM step (#333),
					// not to the expert settings screen.
					if useHuh {
						answers, err = askVMStepHuh(opts, answers)
					} else {
						if _, readErr := in.Peek(1); readErr != nil {
							return 1, fmt.Errorf("aucune réponse ; rien n'a été enregistré : %w", readErr)
						}
						answers, err = askVMStepLine(in, opts, answers)
					}
				} else {
					answers.Advanced = true
					if useHuh {
						answers, err = askInitAdvancedHuh(opts, answers)
					} else {
						if _, readErr := in.Peek(1); readErr != nil {
							return 1, fmt.Errorf("aucune réponse ; rien n'a été enregistré : %w", readErr)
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
				blocked = fmt.Errorf("le projet n'a pas d'origine distante lisible ; configurez une origine GitHub.com pour permettre à l'agent de push")
			case status.TokenError != nil:
				// A store that cannot be read is not a missing token: the
				// remedy is to unlock it, and saying "add a token" would send
				// the user down the wrong path.
				blocked = fmt.Errorf("le trousseau d'identifiants GitHub n'a pas pu être lu : %w", status.TokenError)
			case !status.HasToken:
				blocked = fmt.Errorf("aucun token GitHub n'est enregistré sur ce poste ; ajoutez-en un avec 'codebox auth add github'")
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
				fmt.Printf("\nLa situation GitHub a changé depuis votre réponse : %v\n", blocked)
				fmt.Println("Réouverture des questions ; vos réponses sont conservées.")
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
					return 1, fmt.Errorf("aucune réponse ; rien n'a été enregistré : %w", readErr)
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
			return 1, fmt.Errorf("%s existe déjà ; relancez avec --replace pour le remplacer, ou modifiez-le directement", plan.ManifestPath)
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
				return 1, fmt.Errorf("la configuration sans terminal avec une allocation de ressources élevée exige une confirmation explicite ; relancez avec --yes")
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
			return 1, fmt.Errorf("l'approbation de l'identifiant Context7 n'a pas pu être révoquée ; la sélection du projet n'a pas été modifiée : %w", err)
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
				fmt.Fprintf(os.Stderr, "Attention : impossible de vérifier l'instance Microsandbox %s pour retirer l'enregistrement Context7 (%v) ; l'autorisation de ce poste est révoquée et l'enregistrement obsolète sera retiré au prochain démarrage.\n", instance, err)
				context7Revoked, context7Live = false, false
				err = nil
			} else {
				return 1, fmt.Errorf("l'approbation de ce poste pour Context7 a été révoquée, mais l'identifiant Microsandbox n'a pas pu être révoqué ; la sélection du projet n'a pas été modifiée : %w", err)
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
			return 1, fmt.Errorf("un serveur de modèles local nécessite un runtime prenant en charge l'accès loopback hôte (%s ne le prend pas en charge)", wizardRuntimeDisplayName(reg, plan.Answers.Runtime))
		}
		return 1, fmt.Errorf("un serveur de modèles local n'est pris en charge qu'avec Microsandbox")
	}
	if plan.Answers.Model != "" && modelRefIsLocal(plan.Answers.Model, plan.Answers.Providers) && !hasLocalProvider {
		return 1, fmt.Errorf("le modèle %q exige un serveur local (--local-server)", plan.Answers.Model)
	}
	allowReplace := opts.Replace || (tty && !opts.Yes && opts.Advanced)
	if err := wizard.Apply(plan, allowReplace); err != nil {
		if revokeContext7 {
			return 1, fmt.Errorf("la configuration du projet n'a pas été écrite ; l'autorisation Context7 a été révoquée : %w", err)
		}
		return 1, err
	}
	if plan.Answers.LocalServerCleared || (opts.Set["local-server"] && isClearLocalServerValue(opts.LocalServer)) {
		if err := removeLocalServerFromUserSettings(); err != nil {
			return 1, fmt.Errorf("la configuration du projet a été écrite, mais le serveur local n'a pas pu être retiré des réglages de ce poste : %w", err)
		}
		fmt.Println("Serveur de modèles local retiré du projet et des réglages de ce poste.")
	} else if opts.Set["local-server"] || plan.Answers.LocalServerApproved {
		for _, p := range plan.Answers.Providers {
			if p.Kind == codebox.ProviderLocal {
				if err := approveLocalServerInUserSettings(p); err != nil {
					return 1, fmt.Errorf("la configuration du projet a été écrite, mais l'approbation locale du serveur local n'a pas pu être enregistrée : %w", err)
				}
				break
			}
		}
	}
	if revokeContext7 {
		if context7Revoked && context7Live {
			fmt.Println("Approbation de l'identifiant Context7 révoquée et retirée de la sandbox en cours d'exécution.")
		} else if context7Revoked {
			fmt.Println("Approbation de l'identifiant Context7 révoquée et retirée de la sandbox arrêtée.")
		} else {
			fmt.Println("Approbation de l'identifiant Context7 révoquée sur ce poste.")
		}
	}
	if plan.Answers.GitHubWorkflow {
		if err := approveGitHubForProjectFn(plan.Answers.Root); err != nil {
			return 1, fmt.Errorf("la configuration du projet a été écrite, mais l'accord GitHub n'a pas été enregistré ; lancez 'codebox bindings approve github' : %w", err)
		}
		fmt.Println("Accord GitHub enregistré pour ce projet sur ce poste ; il n'est pas écrit dans le projet.")
	}
	if interactiveReview {
		if conciseCombined {
			for _, warning := range plan.Warnings {
				fmt.Fprintf(os.Stderr, "Attention : %s\n", warning)
			}
			if codebox.InitPlanReplacesCreationFixed(plan) {
				fmt.Println("Si une sandbox existe déjà, le prochain lancement proposera de sauvegarder votre travail puis de la recréer.")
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
			fmt.Println("Projet configuré.")
		} else {
			fmt.Println("\nProjet configuré. Poursuite du lancement…")
		}
	} else if conciseCombined {
		fmt.Println("Projet configuré.\nLancez l'agent : codebox")
	} else {
		fmt.Println("\nProjet configuré.\nLancez l'agent : codebox")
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
		return "cpus", fmt.Errorf("processeurs demandés : %d. Maximum sur ce poste : %d processeurs", answers.CPUs, opts.maxCPUs)
	}
	if !opts.Set["memory-mb"] && answers.MemoryMB != 0 && (answers.MemoryMB < 1 || answers.MemoryMB > opts.maxMemoryMB) {
		return "memory-mb", fmt.Errorf("mémoire demandée : %s. Maximum sur ce poste : %s", codebox.FormatMemorySize(answers.MemoryMB), codebox.FormatMemorySize(opts.maxMemoryMB))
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

func initModelCompatibleWithProvidersWithRegistry(reg *plugin.Registry, model string, providerSettings []codebox.ProviderSettings) bool {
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
		return answers, fmt.Errorf("impossible de lire les plateformes configurées : %w", err)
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
				return answers, fmt.Errorf("la plateforme %s n'est pas configurée sur ce poste ; lancez 'codebox setup' ou choisissez une plateforme enregistrée", requested.Kind)
			}
		}
		answers.Providers = selected
	}
	if len(answers.Providers) == 0 {
		providers, err := resolveWizardProviders(opts.registry(), effectiveUserSettings)
		if err != nil {
			return answers, fmt.Errorf("impossible de résoudre les plateformes du projet : %w", err)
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
		return answers, fmt.Errorf("impossible de résoudre les plateformes du projet : %w", err)
	}
	return answers, nil
}

func isClearLocalServerValue(raw string) bool {
	v := strings.ToLower(strings.TrimSpace(raw))
	return v == "none" || v == "aucun" || v == "off"
}

// detectLocalModelServersFn is the probe seam for `--local-server auto`.
var detectLocalModelServersFn = codebox.DetectLocalModelServers

func resolveInitLocalServer(ctx context.Context, raw string) (codebox.ProviderSettings, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return codebox.ProviderSettings{}, fmt.Errorf("--local-server exige 'auto', 'none', un port (ex. 11434) ou une URL http://localhost:<port>/v1")
	}
	if strings.EqualFold(v, "auto") {
		found := detectLocalModelServersFn(ctx, nil)
		if len(found) == 0 {
			return codebox.ProviderSettings{}, fmt.Errorf("aucun serveur local détecté (ports 11434, 1234, 8080)")
		}
		return codebox.ProviderSettings{
			Kind:    codebox.ProviderLocal,
			Name:    found[0].Name,
			BaseURL: found[0].BaseURL,
		}, nil
	}
	name := "Serveur local"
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
		return codebox.ProviderSettings{}, fmt.Errorf("--local-server : %w", err)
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
				return fmt.Errorf("--local-server nécessite un runtime prenant en charge l'accès loopback hôte (%s ne le prend pas en charge)", wizardRuntimeDisplayName(reg, rt))
			}
			return fmt.Errorf("--local-server n'est pris en charge qu'avec Microsandbox")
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
					return fmt.Errorf("un serveur de modèles local nécessite un runtime prenant en charge l'accès loopback hôte (%s ne le prend pas en charge)", wizardRuntimeDisplayName(reg, rt))
				}
				return fmt.Errorf("un serveur de modèles local n'est pris en charge qu'avec Microsandbox")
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
				return fmt.Errorf("la désactivation du serveur local (--local-server) est incompatible avec un modèle local (--model)")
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
		return fmt.Errorf("--cpus doit être un entier de 1 à %d, reçu %d", codebox.MaxSandboxCPUs, opts.CPUs)
	}
	if opts.Set["memory-mb"] && (opts.MemoryMB < 1 || opts.MemoryMB > codebox.MaxSandboxMemoryMB) {
		return fmt.Errorf("--memory-mb doit être un entier de 1 à %d, reçu %d", codebox.MaxSandboxMemoryMB, opts.MemoryMB)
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
		fmt.Println("OpenCode : agent historique, avec ses greffons et ses MCP. Pi : agent en terminal plus léger, dans la même sandbox.")
	} else {
		for _, ag := range agents {
			desc := strings.TrimSpace(ag.Meta().Description)
			if desc != "" {
				fmt.Printf("  %s : %s\n", ag.Meta().DisplayName, desc)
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
		answer, ok := promptLine(in, "  agent ["+current+"] ("+strings.Join(agentIDs, "/")+") : ")
		if !ok {
			return answers, errInitNoAnswer
		}
		chosen := current
		if strings.TrimSpace(answer) != "" {
			resolved, err := wizardValidateAgentID(reg, answer)
			if err != nil {
				fmt.Printf("  Répondez parmi : %s.\n", strings.Join(agentIDs, ", "))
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
		fmt.Println("Microsandbox : copie filtrée du projet (.env et secrets exclus), démarrage rapide. agent-vm : votre dossier est partagé avec la VM.")
	} else {
		for _, rt := range runtimes {
			desc := strings.TrimSpace(rt.Meta().Description)
			if desc != "" {
				fmt.Printf("  %s : %s\n", rt.Meta().DisplayName, desc)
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
		answer, ok := promptLine(in, "  sandbox ["+string(current)+"] ("+strings.Join(runtimeIDs, "/")+") : ")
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
	fmt.Println("codebox init — configuration du projet")
	fmt.Println()
	if !opts.Set["root"] {
		currentRoot := answers.Root
		fmt.Printf("Racine du projet [%s] :\n", answers.Root)
		answer, ok := promptLine(in, "  racine : ")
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
			fmt.Fprintf(os.Stderr, "Attention : le catalogue de skills pinné du projet est indisponible : %v\n", catalogueErr)
		} else {
			for _, skill := range catalogue {
				answers.KnownSkills = append(answers.KnownSkills, skill.ID)
			}
		}
		if !answers.SkillsSet {
			current, err := currentProjectSkillSelection(answers.Root, opts.Replace)
			if err != nil {
				return answers, fmt.Errorf("impossible de lire les skills actuelles du projet : %w", err)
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
					current = "aucune"
				}
				answer, ok := promptLine(in, fmt.Sprintf("  Skills sélectionnées (%d) [%s] (noms séparés par des virgules; Entrée garde, `none` efface): ", len(answers.Skills), current))
				if !ok {
					return answers, errInitNoAnswer
				}
				if strings.TrimSpace(answer) != "" {
					value := strings.TrimSpace(answer)
					if strings.EqualFold(value, "none") {
						answers.Skills = nil
						answers.SkillsSet = true
					} else {
						selected, err := parseInitSkillSelection(value)
						if err != nil {
							fmt.Printf("  %v. Corrigez votre sélection et réessayez.\n", err)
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
			fmt.Println("La sélection actuelle est conservée. Relancez `codebox init` lorsque le catalogue est accessible pour modifier les skills.")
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
		defaultStorage := "Avec le projet"
		if localOnly {
			defaultStorage = "Sur ce poste uniquement"
		}
		fmt.Println("Où enregistrer les skills ?")
		fmt.Println("  Avec le projet : elles sont versionnées, un coéquipier qui clone le projet les retrouve.")
		fmt.Println("  Sur ce poste uniquement : rien n'est ajouté au repo.")
		answer, ok := promptLine(in, "  stockage ["+defaultStorage+"]: ")
		if !ok {
			return answers, errInitNoAnswer
		}
		answers.SkillsLocalOnly = localOnly
		if strings.TrimSpace(answer) != "" {
			switch strings.ToLower(strings.TrimSpace(answer)) {
			case "projet", "avec le projet", "versioned":
				answers.SkillsLocalOnly = false
			case "poste", "sur ce poste uniquement", "local-only":
				answers.SkillsLocalOnly = true
			default:
				return answers, fmt.Errorf("le stockage doit être 'projet' ou 'poste'")
			}
		}
		answers.SkillsLocalOnlySet = true
	}
	if !opts.Set["mcps"] {
		fmt.Printf("\n%s\n", initMCPStepTitle(opts))
		fmt.Println(codebox.MCPStepIntro)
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
			answer, ok := promptLine(in, "  IDs MCP ["+currentLabel+"] (IDs séparés par des virgules ; Entrée garde la sélection, `none` efface tout) : ")
			if !ok {
				return answers, errInitNoAnswer
			}
			trimmed := strings.TrimSpace(answer)
			if trimmed == "" {
				break
			}
			if strings.EqualFold(trimmed, "none") {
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
			if reason, removed := codebox.RemovedMCPIDs[id]; removed {
				fmt.Printf("  %s : %s.\n", id, reason)
			}
		}
		if codebox.HasBrowserMCPSelection(answers.MCPConnectors) {
			fmt.Println(codebox.BrowserDownloadNote)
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
					return answers, fmt.Errorf("vous avez quitté l'assistant ; rien n'a été écrit")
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
					return answers, fmt.Errorf("vous avez quitté l'assistant ; rien n'a été écrit")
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
					return answers, fmt.Errorf("vous avez quitté l'assistant ; rien n'a été écrit")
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
	fmt.Println("Réglages avancés")
	fmt.Println("Ces valeurs conviennent à la plupart des projets. Modifiez-les seulement si besoin.")

	if !opts.Set["isolation"] {
		fmt.Println()
		fmt.Println("Mode d'isolation :")
		fmt.Println("  complet : l'agent et son interface tournent dans la sandbox")
		fmt.Println("  partiel : l'interface tourne sur votre poste, l'agent dans la sandbox")
		current := answers.Isolation
		if current == "" {
			current = codebox.IsolationFull
		}
		for {
			answer, ok := promptLine(in, "  isolation ["+isolationDisplayName(current)+"] (`default` revient à complet) : ")
			if !ok {
				return answers, errInitNoAnswer
			}
			if strings.TrimSpace(answer) == "" {
				break
			}
			switch strings.ToLower(strings.TrimSpace(answer)) {
			case "default", "défaut":
				answers.Isolation = codebox.IsolationFull
			case "complet", "full":
				answers.Isolation = codebox.IsolationFull
			case "partiel", "backend":
				if err := wizardValidateIsolationChoice(reg, "backend", answers); err != nil {
					fmt.Printf("  %v\n", err)
					continue
				}
				answers.Isolation = codebox.IsolationBackend
			default:
				fmt.Println("  Choisissez complet ou partiel.")
				continue
			}
			break
		}
	}

	if !opts.Set["cpus"] {
		for {
			answer, ok := promptLine(in, fmt.Sprintf("  processeurs [%d] (maximum sur ce poste : %d ; `default` revient à la valeur par défaut) : ",
				resolvedOrDefault(answers.CPUs, codebox.RecommendedDefaultGuestCPUs(opts.hostCPUs)), opts.maxCPUs))
			trimmed := strings.TrimSpace(answer)
			if !ok {
				return answers, errInitNoAnswer
			}
			if trimmed == "" {
				break
			}
			if strings.EqualFold(trimmed, "default") {
				answers.CPUs = 0
				break
			}
			n, convErr := strconv.Atoi(trimmed)
			if convErr != nil {
				fmt.Println("  Entrez un nombre entier.")
				continue
			}
			if n < 1 {
				fmt.Println("  Au moins 1 processeur.")
				continue
			}
			if n > opts.maxCPUs {
				fmt.Printf("  Maximum sur ce poste : %d processeurs.\n", opts.maxCPUs)
				continue
			}
			answers.CPUs = n
			break
		}
	}

	if !opts.Set["memory-mb"] {
		for {
			answer, ok := promptLine(in, fmt.Sprintf("  mémoire [%s] (6 Go conseillés avec chrome-devtools ; `default` revient à la valeur par défaut) : ",
				codebox.FormatMemorySize(resolvedOrDefault(answers.MemoryMB, codebox.RecommendedDefaultGuestMemoryMB(opts.hostMemoryMB)))))
			trimmed := strings.TrimSpace(answer)
			if !ok {
				return answers, errInitNoAnswer
			}
			if trimmed == "" {
				break
			}
			if strings.EqualFold(trimmed, "default") {
				answers.MemoryMB = 0
				break
			}
			n, convErr := codebox.ParseMemorySize(trimmed)
			if convErr != nil {
				fmt.Println("  Format attendu : 4096, 4G ou 2.5G.")
				continue
			}
			if n < 1 {
				fmt.Println("  Au moins 1 Mo.")
				continue
			}
			if n > opts.maxMemoryMB {
				fmt.Printf("  Maximum sur ce poste : %s.\n", codebox.FormatMemorySize(opts.maxMemoryMB))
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
			answer, ok := promptLine(in, "  modèle principal ["+initModelDisplayName(answers.Model)+"] ('défaut' reprend le modèle de setup ; Entrée conserve le choix) : ")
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
		return "partiel"
	}
	return "complet"
}

// promptNoMCPConfirmation asks the zero-selection confirmation and returns
// true when the user keeps an empty MCP set. It reads through the wizard's
// own buffered reader: wrapping `in` in a fresh bufio.Reader here would
// prefetch and discard the answers queued behind this one.
func promptNoMCPConfirmation(in *bufio.Reader) bool {
	fmt.Print("Aucun MCP sélectionné. Continuer sans MCP ? (O/n) ")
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
	fmt.Println("Une skill apporte à l'agent un savoir-faire de l'État : règles, références, exemples.")
	fmt.Println("Il s'en sert quand votre demande s'y rapporte.")
	for _, id := range initSkillOrder {
		check := " "
		if selectedSet[id] {
			check = "x"
		}
		name := strings.TrimPrefix(id, "official/")
		line := fmt.Sprintf("  [%s] %s %s", check, name, initSkillDescriptions[id])
		if ansi.StringWidth(line) > 80 {
			fmt.Printf("  [%s] %s\n      %s\n", check, name, initSkillDescriptions[id])
		} else {
			fmt.Println(line)
		}
	}
	fmt.Println("Saisissez un ou plusieurs noms séparés par des virgules. Entrée garde la sélection.")
	fmt.Println(initSkillsCountLabel(len(selected)))
	retained := retainedInitSkillIDs(selected, initSkillOptions(catalogue))
	if len(retained) > 0 {
		fmt.Printf("Skills déjà configurées hors de la liste conservées si vous saisissez de nouveaux noms : %s. `none` efface tout.\n",
			strings.Join(initSkillNames(retained), ", "))
	}
}

func initSkillsCountLabel(count int) string {
	if count == 1 {
		return "1 skill sélectionnée."
	}
	return fmt.Sprintf("%d skills sélectionnées.", count)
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
			return nil, fmt.Errorf("skill %q inconnue ; choisissez l'un des six noms proposés", name)
		}
		if !seen[id] {
			selected = append(selected, id)
			seen[id] = true
		}
	}
	return selected, nil
}

func confirmNoInitSkills(in *bufio.Reader) (bool, error) {
	fmt.Println("Aucune skill sélectionnée. Continuer sans skill ? (O/n)")
	answer, ok := promptLine(in, "  ")
	if !ok {
		return false, errors.New("aucune réponse à la confirmation de sélection vide de skills")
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
// rendering an empty "compte ,". Both UIs share this so they cannot drift.
func gitHubAccountLabel(p codebox.GitHubProjectStatus) string {
	if p.Login == "" {
		return "token accepté"
	}
	return "compte " + p.Login
}

func gitHubApprovedScreen(p codebox.GitHubProjectStatus, title string) string {
	return fmt.Sprintf(`%s

Repo détecté : %s
Token GitHub : %s, droits vérifiés sur ce repo ✅

Autoriser l'agent à push ses modifications sur une branche
et à ouvrir une pull request en draft sur ce repo ? (O/n)
Vous gardez la main : rien n'est mergé sans votre accord.
`, title, gitHubRepoDisplay(p.Remote), gitHubAccountLabel(p))
}

func gitHubStoreErrorScreen(err error, title string) string {
	return fmt.Sprintf(`%s

Le mot de passe de votre poste protège les identifiants, et il n'a pas pu être
lu. Tant qu'il est verrouillé, codebox ne peut pas savoir si un token GitHub
est disponible.

  > Continuer sans GitHub
    Quitter, déverrouiller le trousseau, puis relancer : codebox init

Détail : %v
`, title, err)
}

func gitHubNoOriginScreen(title string) string {
	return title + `

Ce projet n'est pas relié à GitHub.
L'agent travaille sur une copie du projet. Pour récupérer ses modifications
dans votre dossier, vous les relirez puis les appliquerez avec : codebox workspace apply

  > Continuer
    Quitter, relier le projet à GitHub, puis relancer : codebox init
`
}

// gitHubAvailableForRuntime reports whether the chosen runtime supports the
// GitHub workflow (sealed workspace plus proxy secret transport).
func gitHubAvailableForRuntime(runtime codebox.Runtime) bool {
	return wizardRuntimeSupportsGitHubWorkflow(nil, runtime)
}

func gitHubRuntimeScreen(runtime codebox.Runtime, title string) string {
	return gitHubRuntimeScreenWithRegistry(nil, runtime, title)
}

func gitHubRuntimeScreenWithRegistry(reg *plugin.Registry, runtime codebox.Runtime, title string) string {
	name := string(runtime)
	if name == "" {
		name = string(wizardDefaultRuntime(reg))
	}
	if runtime != "" && runtime != codebox.RuntimeAgentVM {
		return fmt.Sprintf(`%s

Le partage de modifications par GitHub n'est pas disponible avec %s.
Il exige une sandbox à espace de travail scellé et proxy de secrets (comme Microsandbox).

  > Continuer sans GitHub
    Quitter, choisir une autre sandbox dans les questions précédentes, puis relancer
`, title, wizardRuntimeDisplayName(reg, runtime))
	}
	return fmt.Sprintf(`%s

Le partage de modifications par GitHub n'est pas disponible avec %s.
Il fonctionne avec Microsandbox, qui travaille sur une copie isolée du projet.
Avec agent-vm, le dossier du projet est monté dans la sandbox : vous
récupérez les modifications directement dans votre dossier.

  > Continuer sans GitHub
    Quitter, choisir Microsandbox dans les questions précédentes, puis relancer
`, title, name)
}

func gitHubNoTokenScreen(p codebox.GitHubProjectStatus, title string) string {
	return fmt.Sprintf(`%s

Repo détecté : %s
Aucun token GitHub n'est enregistré sur ce poste.

  > Plus tard (codebox auth add github, puis codebox init)
    Ajouter un token maintenant      → même écran qu'au setup (cf. 3.4)
`, title, gitHubRepoDisplay(p.Remote))
}

func gitHubInsufficientScreen(p codebox.GitHubProjectStatus, title string) string {
	return fmt.Sprintf(`%s

Repo détecté : %s
%s

[R] Revérifier  [C] Continuer sans GitHub
`, title, gitHubRepoDisplay(p.Remote), gitHubRightsMessage(p))
}

func gitHubRightsMessage(p codebox.GitHubProjectStatus) string {
	switch p.Rights {
	case codebox.GitHubRepoRightsNoAccess:
		return fmt.Sprintf("Votre token n'a pas accès à %s. Ajoutez ce repo au token sur GitHub.", p.Remote.Repo)
	case codebox.GitHubRepoRightsInsufficient:
		return "Votre token n'a pas les droits nécessaires. Il lui faut Contents et Pull requests en lecture et écriture."
	case codebox.GitHubRepoRightsSSO:
		owner := p.Remote.Repo
		if parts := strings.SplitN(owner, "/", 2); len(parts) == 2 {
			owner = parts[0]
		}
		return fmt.Sprintf("Votre token n'est pas autorisé pour l'organisation %s. Autorisez-le pour cette organisation sur GitHub (Single sign-on), puis revérifiez.", owner)
	case codebox.GitHubRepoRightsOrgPending:
		owner := p.Remote.Repo
		if parts := strings.SplitN(owner, "/", 2); len(parts) == 2 {
			owner = parts[0]
		}
		return fmt.Sprintf("L'organisation %s n'a pas encore approuvé votre token.", owner)
	case codebox.GitHubRepoRightsInvalid:
		return "Votre token n'est plus accepté par GitHub. Vérifiez-le avec « codebox auth add github »."
	default:
		return "Impossible de vérifier les droits de votre token pour le moment (réseau)."
	}
}

var gitHubNoOriginPrompt = "Continuer (Entrée) ou Quitter (q) : "
var gitHubNoTokenPrompt = "Plus tard (Entrée) ou Ajouter un token maintenant (a) : "
var gitHubRightsPrompt = "[R] Revérifier  [C] Continuer sans GitHub : "

// gitHubYesDefault reads the case-1 (O/n) answer. Enter defaults to Oui;
// only an explicit non/non declines.
func gitHubYesDefault(in *bufio.Reader) (bool, error) {
	for {
		// The screen above already ends with the question and its (O/n)
		// hint, so the prompt stays empty rather than asking twice.
		answer, ok := promptLine(in, "")
		if !ok {
			return false, fmt.Errorf("aucune réponse ; rien n'a été écrit")
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "", "o", "oui", "y", "yes":
			return true, nil
		case "n", "non", "no":
			return false, nil
		default:
			fmt.Println("Réponse non reconnue. Répondez O (oui) ou n (non).")
		}
	}
}

// gitHubContinueLoop reads the case-2 choice. It reports true when the user
// chooses to quit init. Enter defaults to Continuer.
func gitHubContinueLoop(in *bufio.Reader) (bool, error) {
	for {
		answer, ok := promptLine(in, gitHubNoOriginPrompt)
		if !ok {
			return false, fmt.Errorf("aucune réponse ; rien n'a été écrit")
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "", "c", "continuer", "continuer sans github":
			return false, nil
		case "q", "quitter":
			return true, nil
		default:
			fmt.Println("Réponse non reconnue. Continuer (Entrée) ou quitter (q).")
		}
	}
}

// gitHubTokenLoop reads the case-3 choice. It reports true when the user
// wants to add a token now. Enter defaults to Plus tard.
func gitHubTokenLoop(in *bufio.Reader) (bool, error) {
	for {
		answer, ok := promptLine(in, gitHubNoTokenPrompt)
		if !ok {
			return false, fmt.Errorf("aucune réponse ; rien n'a été écrit")
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "", "p", "plus tard":
			return false, nil
		case "a", "ajouter", "ajouter un token maintenant", "ajouter un jeton maintenant":
			return true, nil
		default:
			fmt.Println("Réponse non reconnue. Plus tard (Entrée) ou Ajouter maintenant (a).")
		}
	}
}

// gitHubRightsLoop reads the case-4 choice. It reports true when the user
// wants to re-verify. Enter defaults to Continuer sans GitHub.
func gitHubRightsLoop(in *bufio.Reader) (bool, error) {
	for {
		answer, ok := promptLine(in, gitHubRightsPrompt)
		if !ok {
			return false, fmt.Errorf("aucune réponse ; rien n'a été écrit")
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "r", "revérifier", "reverifier":
			return true, nil
		case "", "c", "continuer", "continuer sans github":
			return false, nil
		default:
			fmt.Println("Réponse non reconnue. [R] Revérifier ou [C] Continuer sans GitHub.")
		}
	}
}

// initGitHubAddWizard builds a minimal setup wizard for the "Ajouter un jeton
// maintenant" branch of the case-3 screen. It reuses setup's own token stage,
// so the add flow and its validation are identical to setup's (cf. 3.4).
// StateDir is required to record which store received the token; SkipJournal
// keeps standalone `init` from writing a setup-journal.json that nothing later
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
		return codebox.GitHubRemote{}, fmt.Errorf("le flux GitHub exige un identifiant GitHub enregistré ; ajoutez-en un avec 'codebox auth add github' : %w", err)
	}
	remote, err := codebox.GitHubOriginForProject(context.Background(), root)
	if err != nil {
		return codebox.GitHubRemote{}, fmt.Errorf("le flux GitHub exige une origine distante GitHub.com : %w", err)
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
		return "le modèle a été enregistré sans vérification : aucun identifiant compatible OpenAI ne permet de consulter le catalogue", nil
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
		return "le modèle a été enregistré sans vérification : le catalogue de modèles est injoignable", nil
	}
	found, ok := catalogue.Find(lookupID)
	if !ok {
		// A listed miss is the user's answer being wrong, not a validation
		// outage: stop so the answer can change.
		return "", fmt.Errorf("le modèle %q ne figure pas dans le catalogue ; lancez 'codebox models' pour connaître les identifiants valides", model)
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
			return "", fmt.Errorf("le modèle %q n'est pas un modèle de conversation du catalogue ; lancez 'codebox models' pour connaître les identifiants valides", model)
		}
	}
	return "", nil
}

// initUsage is the init-specific help, kept next to the flags it documents so
// the two cannot drift.
func initUsage() {
	fmt.Print(`Usage : codebox init [options]

Configurez ce projet : où l'agent s'exécute, quel modèle il utilise, de quelle
sandbox il dispose, quels MCP distants il peut employer, et quel identifiant il
peut utiliser. Le résultat est .codebox/project.json (plus lock.json), lu par le
chemin de lancement.

Options :
  --root <dir>            dossier du projet (par défaut : le dossier courant ;
                          la racine d'un worktree Git est utilisée quand le
                          dossier se trouve à l'intérieur d'un worktree)
  --runtime <name>        microsandbox (par défaut) ou agent-vm
  --isolation <level>     full (par défaut) ou backend
  --agent <id>            opencode (par défaut) ou pi ; pi exige l'isolation complète
  --model <id>            modèle de l'agent (ex. openai-compatible/gpt-4.1 ou local/<modèle>) ;
                          vide conserve le défaut intégré
  --local-server <val>    serveur local OpenAI-compatible (Microsandbox uniquement) :
                          'auto' (ports 11434, 1234, 8080), un port, http://localhost:<port>/v1
                          ou 'none' pour le retirer du projet et de ce poste
  --advanced              ouvrir les réglages avancés (modèle, serveur local, ressources)
  --cpus <n>              processeurs de la sandbox (maximum : la capacité détectée du poste)
  --memory-mb <size>      mémoire de la sandbox en MiB ou GiB (ex. 4096, 4G, 2.5G ; maximum : la RAM détectée du poste)
  --credential-ref <ref>  référence d'identifiant OpenAI-compatible du projet (par défaut : la référence globale)
  --provider <kind>       plateforme du projet, répétable : openai-compatible,
                          mistral ou local ; utilise une connexion enregistrée sur le poste
  --github                autoriser l'envoi des modifications vers le repo GitHub du projet
  --skill <id>            sélectionner une skill exacte du catalogue (répétable ; ex. official/rgaa)
  --clear-skills          retirer toutes les skills gérées du projet
  --mcp <id>              sélectionner data-gouv ou context7 (répétable)
  --clear-mcps            retirer tous les MCP distants gérés
  --local-only-skills     garder la sélection et les versions pinnées des skills dans l'état du poste, pas dans le repo
  --versioned-skills      enregistrer la sélection et les versions pinnées des skills dans .codebox/
  --replace               autoriser le remplacement d'un manifeste existant
  --yes, -y               appliquer la configuration sans parcours interactif

Sans terminal, stdin n'est pas un second mode de questions : fournissez les
options nécessaires et --yes. La commande n'attend jamais de réponse et nomme
les entrées manquantes pour que les scripts et la CI puissent les ajouter.
`)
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
		fmt.Fprintf(os.Stderr, "Attention : %s est illisible (%v) ; le lancement ignore les réglages qu'il contient.\n"+
			"            Corrigez-le ou supprimez-le, ou lancez 'codebox init --replace' pour le réécrire.\n",
			codebox.ProjectManifestPath(projectRoot), err)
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
		return false, 1, fmt.Errorf("ce projet n'a pas de configuration (%s) et aucun terminal n'est disponible pour la demander.\n"+
			"Lancez 'codebox init --root %q --yes' pour accepter les valeurs par défaut, ou 'codebox init' dans un terminal pour choisir",
			codebox.ProjectManifestPath(projectRoot), projectRoot)
	}
	if given == nil && !stdoutIsTTY() {
		return false, 1, fmt.Errorf("la configuration interactive du projet exige que la sortie standard soit un terminal ; elle est redirigée ou pointe vers %s", os.DevNull)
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
