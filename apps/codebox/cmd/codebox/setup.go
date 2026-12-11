package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/huh/v2"
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/packages/plugins"
	"golang.org/x/term"
)

// setupCmd implements `codebox setup` (P11): the global setup wizard.
// Stages: preflight (read-only, fatal blockers first — no credential prompt
// before a fatal virtualization failure) -> provider credentials (masked,
// validated; rejection vs network failure distinguished) -> optional GitHub
// credential -> editable git identity -> model selection -> review ->
// apply (settings; the managed runtime downloads later at project launch).
// An interrupted setup resumes at the unfinished stage via the host journal.
//
//	setup                          # interactive wizard
//	setup doctor                   # read-only diagnosis, no prompts, no writes
//	setup doctor --json            # machine-readable read-only diagnosis
//	setup --credential-store <id>  # select a registered credential store plugin
//	setup --fallback               # use the consented file credential store
//	setup --no-color               # plain terminal output
//
// The setup wizard retains its line-based rendering for pasted and non-TTY
// input. The read-only doctor report uses the installed TUI table library
// only when stdout is a styled terminal; both renderers consume engine data.
func setupCmd(args []string) (int, error) {
	return setupCmdWithStore(args, "")
}

func setupCmdWithStore(args []string, globalStore string) (int, error) {
	inv, err := newInvocation(nil, globalStore, false)
	if err != nil {
		return 2, err
	}
	return setupCmdWithInvocation(inv, args)
}

func setupCmdWithInvocation(inv InvocationContext, args []string) (int, error) {
	sub := ""
	fallback, noColor, jsonOutput := false, false, false
	checkComplete := false
	storeID := strings.TrimSpace(inv.ExplicitStore)
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "doctor":
			sub = "doctor"
		case a == "--fallback":
			fallback = true
		case a == "--credential-store" || strings.HasPrefix(a, "--credential-store="):
			val := ""
			if a == "--credential-store" {
				if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
					return 2, fmt.Errorf("--credential-store exige un identifiant de plugin")
				}
				i++
				val = args[i]
			} else {
				val = strings.TrimPrefix(a, "--credential-store=")
			}
			val = strings.TrimSpace(val)
			if val == "" {
				return 2, fmt.Errorf("--credential-store exige un identifiant de plugin")
			}
			if storeID != "" && storeID != val {
				return 2, fmt.Errorf("Sélectionnez exactement un trousseau d'identifiants.")
			}
			storeID = val
		case a == "--no-color":
			noColor = true
		case a == "--json":
			jsonOutput = true
		case a == "--check-complete":
			checkComplete = true
		default:
			return 2, fmt.Errorf("argument inconnu pour setup : %s (attendu : doctor, --credential-store, --fallback, --no-color, --json ou --check-complete)", a)
		}
	}
	if checkComplete {
		if len(args) != 1 || storeID != "" {
			return 2, fmt.Errorf("--check-complete ne prend pas d'autre argument")
		}
		return setupCheckComplete()
	}
	if jsonOutput && sub != "doctor" {
		return 2, fmt.Errorf("--json n'est valable qu'avec 'codebox setup doctor'")
	}
	var err error
	inv, err = inv.WithCredentialStore(storeID, fallback)
	if err != nil {
		return 2, err
	}
	explicitStoreID := inv.ExplicitStore
	inv, err = inv.EnsureRegistry()
	if err != nil {
		return 1, err
	}
	checkStore := explicitStoreID
	if checkStore == "" {
		checkStore = strings.TrimSpace(os.Getenv(core.EnvCredentialStore))
	}
	if checkStore != "" {
		if _, err := inv.Registry.CredentialStore(checkStore); err != nil {
			return 2, err
		}
		if checkStore == "file" {
			fallback = true
			inv.Fallback = true
			if inv.ExplicitStore == "" {
				inv.ExplicitStore = "file"
			}
		}
	}
	if noColor {
		// --no-color promises plain terminal output; the line renderer
		// emits no styling, so keep it even on a TTY.
		previous := wizardNoColor
		defer func() { wizardNoColor = previous }()
		wizardNoColor = true
	}
	if sub == "doctor" {
		return setupDoctorCmd(jsonOutput)
	}
	if isTTY() && !stdoutIsTTY() {
		return 1, fmt.Errorf("la configuration interactive exige que la sortie standard soit un terminal ; elle est redirigée ou pointe vers %s", os.DevNull)
	}
	return setupRunCmdWithInvocation(inv, fallback)
}

// setupDoctorCmd prints the read-only diagnosis. Its probes are injectable so
// tests do not depend on the host's KVM state, PATH, network, or settings.
var setupDoctorCollectFn = func() codebox.DiagnosticsReport {
	return (codebox.Diagnostics{}).Collect(context.Background())
}

// setupPreflightFn runs the host preflight the wizard gates on. It is a package
// variable so tests can reach the fresh-start branch (intro, then the first
// prompt) on a host where the real preflight would be fatal, such as a
// KVM-less CI runner.
var setupPreflightFn = func(ctx context.Context) codebox.SetupPreflight {
	return (codebox.SetupPreflighter{}).RunPreflight(ctx)
}

func setupDoctorCmd(jsonOutput bool) (int, error) {
	report := setupDoctorCollectFn()
	if jsonOutput {
		if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
			return 1, err
		}
		if report.Fatal || hasFailedDiagnostics(report) {
			return 1, nil
		}
		return 0, nil
	}
	if doctorRendererFn() {
		fmt.Println(huhDiagnosticsDescription(report))
	} else {
		printDiagnosticsPlain(report)
	}
	if report.Fatal || hasFailedDiagnostics(report) {
		fmt.Println("Résultat : au moins un contrôle a échoué. Corrigez les échecs ci-dessus puis relancez.")
		return 1, nil
	}
	fmt.Println("Résultat : aucun problème bloquant détecté. Lancez 'codebox' dans un dossier de projet pour démarrer.")
	return 0, nil
}

// printDiagnosticsPlain is the stable non-TTY representation: no styling, no
// terminal control, and the same section/item/status facts as the TUI view.
func printDiagnosticsPlain(report codebox.DiagnosticsReport) {
	fmt.Printf("Plateforme : %s\n", report.Platform)
	for _, section := range report.Sections {
		fmt.Println(section.Title + ":")
		for _, item := range section.Items {
			fmt.Printf("  %s: %s (%s)\n", item.Name, item.Value, item.Status)
			if item.Detail != "" {
				fmt.Printf("    %s\n", item.Detail)
			}
		}
	}
}

func hasFailedDiagnostics(report codebox.DiagnosticsReport) bool {
	for _, section := range report.Sections {
		for _, item := range section.Items {
			if item.Status == codebox.DiagnosticFailed {
				return true
			}
		}
	}
	return false
}

func yn(b bool) string {
	if b {
		return "ok"
	}
	return "ÉCHEC"
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f Go", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f Mo", float64(n)/(1<<20))
	default:
		return strconv.FormatInt(n, 10) + " o"
	}
}

// setupCompletedFn is the shared machine-completion probe used by the wizard
// and by installers deciding whether an upgrade should launch setup. It reads
// only non-secret settings and journal state, never the credential store.
var setupCompletedFn = func() (bool, error) {
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		return false, err
	}
	return codebox.HasCompletedSetup(codebox.DefaultFS, codebox.DefaultStateDir(), settingsPath)
}

// setupCheckComplete is the installer's quiet, read-only completion probe.
// Incomplete and unreadable states both refuse the "complete" answer; the
// installer can then take its existing setup-or-error path.
func setupCheckComplete() (int, error) {
	complete, err := setupCompletedFn()
	if err != nil {
		return 1, err
	}
	if !complete {
		return 1, nil
	}
	return 0, nil
}

// setupRunCmd runs the interactive wizard. Every prompt reads one line;
// empty + Ctrl-D (EOF) cancels the current stage, and "cancel" at the first
// prompt of the flow exits with the journal preserved for a later resume.
func setupRunCmd(fallback bool) (int, error) {
	return setupRunCmdWithStore("", fallback)
}

func setupRunCmdWithStore(storeID string, fallback bool) (int, error) {
	inv, err := newInvocation(nil, storeID, fallback)
	if err != nil {
		return 2, err
	}
	return setupRunCmdWithInvocation(inv, fallback)
}

func setupRunCmdWithInvocation(inv InvocationContext, fallback bool) (int, error) {
	return setupWizardRunWithInvocation(inv, fallback, bufio.NewReader(os.Stdin), nil, nil, nil)
}

// setupIntroScreen is the first thing a fresh `codebox setup` shows. It is
// displayed only when the run can both render it and read the answer, so a
// piped run (no terminal) is never blocked waiting for a keypress nobody can
// send. The banner is the one the README opens with.
const setupIntroScreen = "               _      _\n" +
	"  ___ ___   __| | ___| |__   _____  __\n" +
	" / __/ _ \\ / _` |/ _ \\ '_ \\ / _ \\ \\/ /\n" +
	"| (_| (_) | (_| |  __/ |_) | (_) >  <\n" +
	" \\___\\___/ \\__,_|\\___|_.__/ \\___/_/\\_\\\n" +
	`
codebox : coder avec l'IA dans une sandbox isolée.

Cette configuration se fait une seule fois sur ce poste.
Durée : quelques minutes pour répondre aux questions. Espace disque : au moins 1 Go libre pour la sandbox.

3 étapes :
  1. Plateformes d'inférence (au moins une) : Compatible OpenAI, Mistral AI ou serveur local.
  2. Sélection des modèles à utiliser.
  3. GitHub (facultatif) : pour push les modifications sur GitHub en pull request.

Vos identifiants sont enregistrés au fil des questions,
pour que la configuration puisse reprendre si elle est interrompue.
Appuyez sur Entrée pour commencer, ou sur Ctrl+C pour quitter.
`

// setupIntroFn reports whether the intro screen can be shown and answered: it
// needs both an input terminal (to read the keypress) and an output terminal
// (otherwise the screen goes to a file and the program blocks on an invisible
// prompt). It is a package variable so tests can exercise the intro without a
// terminal.
var setupIntroFn = func() bool { return stdinIsTTYFn() && stdoutIsTTY() }

// waitForEnterFn reads one Enter press from the terminal. It is a package
// variable so tests can exercise the intro without a terminal.
var waitForEnterFn = waitForEnter

// waitForEnter waits for one Enter press on the terminal. Two constraints meet
// here:
//
//   - a buffered reader would pull in whatever the user pasted after the
//     newline, and that typed-ahead text belongs to the next prompt — the
//     API key, which readPassword reads straight from the terminal and
//     would never see;
//   - with echo on, a key pasted together with Enter is printed and stays in
//     the scrollback before the password prompt can hide it.
//
// On a terminal, term.ReadPassword satisfies both: it turns echo off and reads
// exactly one line (the kernel hands over complete lines, so a following line
// stays queued). Off a terminal there is nothing to echo-hide and no key
// prompt to protect, so a byte-at-a-time read keeps the "consume only the
// newline" contract for piped input.
func waitForEnter() bool {
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		if _, err := term.ReadPassword(fd); err != nil {
			return false
		}
		fmt.Println()
		return true
	}
	one := make([]byte, 1)
	for {
		n, err := os.Stdin.Read(one)
		if n > 0 && one[0] == '\n' {
			return true
		}
		if err != nil {
			return false
		}
	}
}

// printSetupIntro shows the intro and waits for Enter. It returns false when
// the user could not be read (end of input), so the caller stops without
// having written anything.
func printSetupIntro() bool {
	fmt.Print(setupIntroScreen)
	fmt.Println()
	if !waitForEnterFn() {
		fmt.Println("Configuration interrompue.")
		return false
	}
	return true
}

// setupWizardRun is the testable core of the wizard: input comes from in,
// and credential validation is injectable so tests never hit the network. The
// ensure argument remains available to the engine's runtime-install primitive,
// but setup completion itself never downloads a runtime (#461).
func setupWizardRun(fallback bool, in *bufio.Reader, validate func(context.Context, string) error, ensure func(context.Context) error, catalogue func(model string) string) (int, error) {
	return setupWizardRunWithStore("", fallback, in, validate, ensure, catalogue)
}

func setupWizardRunWithStore(storeID string, fallback bool, in *bufio.Reader, validate func(context.Context, string) error, ensure func(context.Context) error, catalogue func(model string) string) (int, error) {
	inv, err := newInvocation(nil, storeID, fallback)
	if err != nil {
		return 2, err
	}
	return setupWizardRunWithInvocation(inv, fallback, in, validate, ensure, catalogue)
}

func setupWizardRunWithInvocation(inv InvocationContext, fallback bool, in *bufio.Reader, validate func(context.Context, string) error, ensure func(context.Context) error, catalogue func(model string) string) (int, error) {
	inv, err := inv.EnsureRegistry()
	if err != nil {
		return 1, err
	}
	storeID := inv.ExplicitStore
	fallback = fallback || inv.Fallback
	stateDir := codebox.DefaultStateDir()
	fs := codebox.DefaultFS

	j, err := codebox.ReadSetupJournal(fs, stateDir)
	if err != nil {
		return 1, err
	}
	// A resumed run reuses the store the interrupted run used (journal
	// StoreKind), so credentials never split across two stores. An explicit
	// --credential-store or --fallback flag still wins.
	if storeID == "" && !fallback && j.StoreKind == "file" {
		fallback = true
		inv.Fallback = true
		inv.ExplicitStore = "file"
	}
	if storeID != "" || fallback {
		if scope := codebox.NormalizeCredentialStoreScope(storeID); fallback {
			inv.StoreScope = "file"
		} else if scope != "" {
			inv.StoreScope = scope
		}
	}
	ctx := inv.Context(context.Background())
	if j.Stage == codebox.StagePreflight && len(j.CredentialKinds) == 0 && j.GitName == "" {
		// Fresh start: preflight first, so a fatal blocker surfaces before
		// any prompt.
		res := setupPreflightFn(ctx)
		j.Preflight = res
		if res.Fatal {
			fmt.Println("Ce poste ne peut pas exécuter la sandbox de codebox :")
			printPreflight(res)
			_ = codebox.WriteSetupJournal(fs, stateDir, j)
			return 1, fmt.Errorf("installation interrompue : corrigez les points ci-dessus, puis relancez 'codebox setup'")
		}
		if path, perr := codebox.UserSettingsPath(); perr == nil {
			if _, rerr := codebox.ReadUserSettings(fs, path); errors.Is(rerr, codebox.ErrLegacySchema) {
				fmt.Println("Ancienne configuration utilisateur détectée ; 'codebox setup' va la régénérer au format v3.")
			}
		}
		// A completed installation being reconfigured is not a fresh start and
		// must not announce a one-time setup. It still runs the same preflight,
		// then offers the saved settings as defaults.
		completed, err := setupCompletedFn()
		if err != nil {
			return 1, err
		}
		if completed {
			fmt.Println("Configuration existante détectée ; les valeurs enregistrées sont proposées par défaut.")
		} else if setupIntroFn() {
			// Intro before any prompt on a genuinely fresh run. A resumed run
			// skips it (the else branch below).
			if !printSetupIntro() {
				recordSetupAbandon(stateDir, "intro")
				return 1, nil
			}
		}
		j.Stage = codebox.StageCredential
		if err := codebox.WriteSetupJournal(fs, stateDir, j); err != nil {
			return 1, err
		}
	} else {
		fmt.Println("Reprise de la configuration là où elle s'était arrêtée (les clés déjà enregistrées sont conservées).")
	}

	w := newSetupWizardWithStore(fs, stateDir, storeID, fallback, validate, ensure)

	// Stage: inference platforms and their keys.
	providers, err := setupPlatformStage(ctx, w, in, fallback, &j, fs, stateDir)
	if err != nil {
		return 1, err
	}

	// Stage: model selection (catalogue-validated when reachable). It runs
	// right after the provider keys because the catalogue check needs them,
	// and because the announced flow is key -> models -> GitHub.
	// A journal has the run's own working value; without one (a completed
	// install being reconfigured) the saved user setting is the current value,
	// so an unanswered prompt must not look like "clear the model".
	model := j.DefaultModel
	modelAnswered := j.ModelChosen
	models := append([]string(nil), j.Models...)
	if !modelAnswered {
		if settings, ok := currentUserSettings(); ok {
			model = settings.DefaultModel
			models = append([]string(nil), settings.Models...)
		}
	}
	if len(models) == 0 && hasDefaultOpenAICompatibleProvider(providers) {
		models = setupModelIDsWithLegacyDefault(model)
	}
	if model == "" {
		if hasDefaultOpenAICompatibleProvider(providers) {
			model = defaultSetupModel()
		}
	} else {
		model = canonicalSetupModelRef(model)
	}
	models, model = reconcileSetupModelsForProviders(providers, models, model)
	fmt.Println()
	if wizardHuhFn() {
		selected, defaultModel, ok, err := promptSetupModelsWithContext(ctx, providers, models, model)
		if errors.Is(err, huh.ErrUserAborted) {
			fmt.Println("Configuration annulée.")
			recordSetupAbandon(stateDir, "models")
			return 1, nil
		}
		if err != nil {
			return 1, err
		}
		if ok {
			models, model, modelAnswered = selected, defaultModel, true
		}
	} else {
		fmt.Println("Modèles (références séparées par des virgules, par exemple openai-compatible/gpt-4.1 ou mistral/mistral-large-latest ; Entrée conserve la sélection actuelle) :")
		for {
			chosen, answered := promptLine(in, "Modèles : ")
			if !answered {
				if len(models) == 0 {
					return 1, fmt.Errorf("aucun modèle valide pour les plateformes configurées ; relancez 'codebox setup' pour en choisir un")
				}
				break
			}
			if strings.TrimSpace(chosen) == "" && len(models) == 0 {
				fmt.Println("Aucun modèle valide n'est actuellement sélectionné. Saisissez au moins un identifiant de modèle.")
				continue
			}
			if strings.TrimSpace(chosen) != "" {
				models = parseSetupModelIDs(chosen)
				if len(models) == 0 {
					return 1, fmt.Errorf("sélectionnez au moins un modèle")
				}
				models, model = reconcileSetupModelsForProviders(providers, models, "")
				if len(models) == 0 {
					fmt.Println("Aucun modèle valide n'est actuellement sélectionné. Saisissez au moins un identifiant de modèle.")
					continue
				}
				model = setupModelRefForSelectedWithProviders(providers, models[0])
			}
			modelAnswered = true
			break
		}
	}
	// Validate against the P10 catalogue when it is reachable; an
	// unreachable catalogue (first run offline, or the endpoint down) is a
	// warning, not a blocker — the key itself was already validated above.
	if model != "" {
		for _, id := range models {
			target, lookupID, ok := resolveCatalogueProviderForModel(providers, id)
			if !ok {
				continue
			}
			var warn string
			if catalogue != nil {
				ref := providerInstanceModelRef(target, lookupID)
				warn = catalogue(ref)
			} else {
				warn = validateModelAgainstProviderCatalogueWithContext(ctx, target, id)
			}
			if warn != "" {
				fmt.Fprintf(os.Stderr, "Attention : %s\n", warn)
			}
		}
	}
	// Record the choice immediately. The GitHub and git-identity stages come
	// next and can be aborted; without this, resuming would reload the stale
	// journal value and lose a model the user had already picked.
	//
	// The in-memory j must be updated too: later stages write the whole journal
	// back, so a journal-only write here would be overwritten by the stale copy.
	//
	// Only an ANSWERED choice is journaled. An unanswered prompt (EOF, Ctrl-D)
	// leaves the saved setting alone: resetting it would silently undo a
	// configuration the user never asked to change.
	// Preserve answered-ness separately so a resumed run can distinguish an
	// explicit selection from an interruption before the prompt was answered.
	if modelAnswered && (j.DefaultModel != model || !sameStrings(j.Models, models) || !j.ModelChosen) {
		j.DefaultModel = model
		j.Models = append([]string(nil), models...)
		j.ModelChosen = true
		if err := codebox.WriteSetupJournal(fs, stateDir, j); err != nil {
			return 1, err
		}
	}

	// Stage: optional GitHub credential. "Plus tard" is the default and
	// blocks nothing: an unreadable answer (EOF, aborted form) anywhere in
	// the stage is treated as "Plus tard", never as a cancellation — the
	// stage exists to help, not to gate the rest of setup.
	hasGitHub := codebox.ContainsCredentialKind(j.CredentialKinds, "github")
	if !hasGitHub || j.GitHubReplacePending {
		if j.SkipGitHub && !j.GitHubReplacePending {
			// A resumed run keeps the earlier "no" without re-asking.
		} else {
			fmt.Println()
			fmt.Println(githubScreenText(fallback))
			addGitHub := false
			if wizardHuhFn() {
				choice := "later"
				err := huhRun(huh.NewForm(
					huh.NewGroup(
						huh.NewSelect[string]().
							Options(
								huh.NewOption("Ajouter un token maintenant", "add"),
								huh.NewOption("Plus tard (codebox auth add github)", "later"),
							).
							Value(&choice),
					),
				))
				if err != nil && !errors.Is(err, huh.ErrUserAborted) {
					return 1, err
				}
				addGitHub = err == nil && choice == "add"
			} else {
				addGitHub = githubAddChoice(in)
			}
			stored := false
			githubLogin := ""
			githubVerified := false
			if addGitHub {
				var err error
				stored, githubLogin, githubVerified, err = githubTokenStage(ctx, w, in)
				if err != nil {
					return 1, err
				}
			}
			if stored {
				j.CredentialKinds = addCredentialKind(j.CredentialKinds, "github")
				j.GitHubLogin = githubLogin
				j.GitHubVerified = &githubVerified
				j.GitHubReplacePending = false
				j.SkipGitHub = false
			} else {
				if hasGitHub {
					if j.GitHubReplacePending {
						fmt.Println("Le token précédent est conservé. Le remplacement reste à terminer lors de la reprise.")
						j.SkipGitHub = false
					} else {
						fmt.Println("Le token déjà enregistré est conservé.")
					}
				} else {
					fmt.Println(githubLaterMessage)
					j.SkipGitHub = true
				}
			}
			if err := codebox.WriteSetupJournal(fs, stateDir, j); err != nil {
				return 1, err
			}
		}
	}

	// Stage: git identity (editable, defaulting to the host git config).
	if j.GitName == "" || j.GitEmail == "" {
		fmt.Println()
		name, email := j.GitName, j.GitEmail
		if strings.TrimSpace(name) == "" || strings.TrimSpace(email) == "" {
			hostName, hostEmail := hostGitIdentityFn()
			if strings.TrimSpace(name) == "" {
				name = hostName
			}
			if strings.TrimSpace(email) == "" {
				email = hostEmail
			}
		}
		if strings.TrimSpace(name) == "" || strings.TrimSpace(email) == "" {
			fmt.Println("L'agent signe ses commits à votre nom. Votre git config n'en contient pas : indiquez-les.")
		}
		if wizardHuhFn() {
			var fields []huh.Field
			if strings.TrimSpace(name) == "" {
				fields = append(fields, huh.NewInput().Title("Prénom et nom").Value(&name))
			}
			if strings.TrimSpace(email) == "" {
				fields = append(fields, huh.NewInput().Title("Adresse e-mail").Value(&email))
			}
			err := runSetupIdentityForm(fields)
			if errors.Is(err, huh.ErrUserAborted) {
				// Identity is persisted here, not at final apply: an
				// abort must cancel setup, not save partial values.
				fmt.Println("\nConfiguration annulée.")
				recordSetupAbandon(stateDir, "identity")
				return 1, nil
			}
			if err != nil && !errors.Is(err, huh.ErrUserAborted) {
				return 1, err
			}
		} else {
			if strings.TrimSpace(name) == "" {
				prompted, _ := promptLine(in, identityPrompt("Prénom et nom", name))
				if strings.TrimSpace(prompted) != "" {
					name = prompted
				}
			}
			if strings.TrimSpace(email) == "" {
				prompted, _ := promptLine(in, identityPrompt("Adresse e-mail", email))
				if strings.TrimSpace(prompted) != "" {
					email = prompted
				}
			}
		}
		if strings.TrimSpace(name) == "" || strings.TrimSpace(email) == "" {
			return 1, fmt.Errorf("le nom et l'adresse e-mail sont nécessaires pour signer les commits")
		}
		j.GitName, j.GitEmail = strings.TrimSpace(name), strings.TrimSpace(email)
		if err := codebox.WriteSetupJournal(fs, stateDir, j); err != nil {
			return 1, err
		}
	}

	// Statistics are opt-in via `codebox stats on` (#462). Preserve any
	// existing explicit choice (durable or journaled) without prompting during
	// setup; new or undecided installations remain off by default.
	statsEnabled, statsAsked := codebox.ReadStatsConsent(fs, userSettingsPathOrEmpty())
	if j.StatsConsentAsked {
		statsEnabled, statsAsked = j.StatsEnabled, true
	}
	consentDurableEnabled, consentDurableAsked := statsEnabled, statsAsked
	j.StatsEnabled = statsEnabled
	if j.GitHubReplacePending {
		fmt.Println("Remplacement GitHub annulé ; le token existant sera conservé.")
		j.GitHubReplacePending = false
		if err := codebox.WriteSetupJournal(fs, stateDir, j); err != nil {
			return 1, err
		}
	}

	// Apply: write the settings (only now — an interrupted run must leave
	// the settings untouched), then install the runtime.
	if err := w.SaveIdentity(j.GitName, j.GitEmail); err != nil {
		return 1, err
	}
	// Re-resolve consent at apply time: the runtime install below can take
	// minutes, during which the user may run `stats on` or `stats off` in
	// another terminal. Only a durable decision that CHANGED since the
	// consent answer counts as external; an unchanged durable value is the
	// user's own answer in this wizard, not something to override it.
	if latest, latestAsked := codebox.ReadStatsConsent(fs, userSettingsPathOrEmpty()); latestAsked && (latest != consentDurableEnabled || latestAsked != consentDurableAsked) {
		statsEnabled, statsAsked = latest, true
		j.StatsEnabled = latest
		j.StatsConsentAsked = true
	} else if latest, jerr := codebox.ReadSetupJournal(fs, stateDir); jerr == nil && latest.StatsConsentAsked {
		statsEnabled, statsAsked = latest.StatsEnabled, true
	}
	if err := w.SaveSettings(model, models, modelAnswered, providers, statsEnabled, statsAsked); err != nil {
		return 1, err
	}
	// The configuration is applied (#333): the recap is the summary of what
	// was written, not a gate before the write.
	fmt.Println()
	fmt.Println("Récapitulatif")
	keyStore := "le trousseau"
	if fallback {
		keyStore = "un fichier protégé"
	}
	var platformNames []string
	for _, provider := range providers {
		platformNames = append(platformNames, provider.Name)
	}
	fmt.Printf("  Plateformes         %s\n", strings.Join(platformNames, ", "))
	for _, provider := range providers {
		if provider.NoKey {
			fmt.Printf("  %-19s %s (sans clé)\n", provider.Name, provider.BaseURL)
			continue
		}
		status := "vérifiée"
		if entry, ok := j.Platform(provider.Kind); ok && entry.Verified != nil {
			if !*entry.Verified {
				status = "non vérifiée"
			}
		} else if provider.Kind == codebox.ProviderOpenAICompatible {
			if j.OpenAICompatibleVerified == nil {
				status = "état inconnu (journal historique)"
			} else if !*j.OpenAICompatibleVerified {
				status = "non vérifiée"
			}
		}
		fmt.Printf("  Clé %-16s enregistrée dans %s (%s)\n", provider.Name, keyStore, status)
	}
	if j.Preflight.DiskFreeBytes > 0 {
		fmt.Printf("  Espace disque       %s disponibles\n", humanBytes(j.Preflight.DiskFreeBytes))
	}
	if codebox.ContainsCredentialKind(j.CredentialKinds, "github") {
		if j.GitHubVerified == nil {
			fmt.Println("  GitHub              token enregistré, état de vérification inconnu (journal historique)")
		} else if !*j.GitHubVerified {
			fmt.Println("  GitHub              token enregistré, non vérifié")
		} else if j.GitHubLogin != "" {
			fmt.Printf("  GitHub              token vérifié, compte @%s\n", j.GitHubLogin)
		} else {
			fmt.Println("  GitHub              token vérifié, compte non disponible")
		}
	} else {
		fmt.Println("  GitHub              plus tard")
	}
	fmt.Printf("  Signature commits   %s <%s>\n", strings.TrimSpace(j.GitName), strings.TrimSpace(j.GitEmail))
	if model != "" {
		selectedModels := make([]string, 0, len(models))
		for _, id := range models {
			selectedModels = append(selectedModels, setupModelLabel(id))
		}
		fmt.Printf("  Modèles             %s (par défaut : %s)\n", strings.Join(selectedModels, ", "), setupModelLabel(model))
	} else if !modelAnswered {
		// The prompt was never answered: the saved setting is untouched, so the
		// recap must not announce a change the run will not make.
		fmt.Println("  Modèles             sélection actuelle conservée")
	} else {
		fmt.Println("  Modèles             DeepSeek V4 Flash (par défaut)")
	}
	if statsEnabled {
		fmt.Println("  Statistiques d'usage : partagées (désactiver avec 'codebox stats off')")
	} else {
		fmt.Println("  Statistiques d'usage : désactivées (activer avec 'codebox stats on')")
	}
	fmt.Println()
	fmt.Println(setupRuntimeSummary(j.Preflight))
	if err := w.CompleteSetup(); err != nil {
		return 1, fmt.Errorf("la configuration a été enregistrée, mais son état final n'a pas pu être écrit : %w", err)
	}
	codebox.RecordStatsEvent(fs, stateDir, codebox.StatsEventInput{
		Kind:    "setup",
		Version: version,
		Setup: &codebox.SetupStats{
			Platforms:    setupStatsProviders(providers),
			Models:       append([]string(nil), j.Models...),
			DefaultModel: j.DefaultModel,
			GitHubToken:  codebox.ContainsCredentialKind(j.CredentialKinds, "github") || setupCredentialPresentFn(ctx, codebox.CredentialGithub),
			GitConfig:    strings.TrimSpace(j.GitName) != "" && strings.TrimSpace(j.GitEmail) != "",
		},
	})
	fmt.Println()
	fmt.Println(setupCompletionMessage())
	return 0, nil
}

// newSetupWizard builds the shared credential-stage engine used by both the
// standalone machine setup and the combined machine-and-project first run.
func newSetupWizard(fs codebox.FS, stateDir string, fallback bool, validate func(context.Context, string) error, ensure func(context.Context) error) codebox.SetupWizard {
	return newSetupWizardWithStore(fs, stateDir, "", fallback, validate, ensure)
}

func newSetupWizardWithStore(fs codebox.FS, stateDir, storeID string, fallback bool, validate func(context.Context, string) error, ensure func(context.Context) error) codebox.SetupWizard {
	validateOpenAICompatibleKey := func(ctx context.Context, key string) error {
		if validate != nil {
			return validate(ctx, key)
		}
		probe := codebox.ValidateOpenAICompatibleKey(ctx, nil, key)
		switch {
		case probe.Rejected:
			return codebox.RejectedCredentialError{Detail: probe.Detail}
		case probe.Unreachable:
			return fmt.Errorf("impossible de joindre l'endpoint compatible OpenAI : %s", probe.Detail)
		}
		return nil
	}
	return codebox.SetupWizard{
		FS:       fs,
		StateDir: stateDir,
		Store: func(ctx context.Context) (codebox.SetupStore, error) {
			if inv, ok := invocationFromContext(ctx); ok {
				merged, err := inv.WithCredentialStore(storeID, fallback)
				if err != nil {
					return nil, err
				}
				store, _, err := merged.OpenAuthStore()
				return store, err
			}
			store, _, err := authStoreFor(storeID, fallback)
			return store, err
		},
		ValidateOpenAICompatible: validateOpenAICompatibleKey,
		ValidateProvider: func(ctx context.Context, provider codebox.InferenceProvider, key string) codebox.CredentialProbe {
			if validate != nil && isDefaultOpenAICompatibleProvider(provider) {
				if err := validate(ctx, key); err != nil {
					var rejected codebox.RejectedCredentialError
					if errors.As(err, &rejected) {
						return codebox.CredentialProbe{Rejected: true, Detail: rejected.Detail}
					}
					return codebox.CredentialProbe{Unreachable: true, Detail: err.Error()}
				}
				return codebox.CredentialProbe{}
			}
			return validateWizardProviderKey(ctx, wizardRegistryFromContext(ctx), provider, key)
		},
		ValidateGitHub: githubTokenProbeFn,
		EnsureRuntime:  ensure,
	}
}

// setupPlatformStage asks which inference platforms to connect and stores one
// key per platform. A resumed run reuses the journal's platform set and skips
// the platforms whose key is already stored; "Modifier" re-asks everything.
// setupCredentialPresentFn reports whether a platform's credential actually
// exists in the store. It is a seam so tests do not read the host keychain.
var setupCredentialPresentFn = func(ctx context.Context, kind codebox.CredentialKind) bool {
	if scope, ok := credentialStoreScopeFromContext(ctx); ok && scope != "" {
		_, err := codebox.ReadStoredCredentialFrom(ctx, kind, scope)
		return err == nil
	}
	_, err := codebox.ReadStoredCredential(ctx, kind)
	return err == nil
}

var setupChoosePlatformsFn = chooseSetupPlatforms

var setupResumePlatformsFn = confirmResumePlatforms

// providerSettingsOf converts resolved providers back to the settings form,
// preserving instance IDs and plugin-owned configuration for multi-instance setups.
func providerSettingsOf(providers []codebox.InferenceProvider) []codebox.ProviderSettings {
	out := make([]codebox.ProviderSettings, 0, len(providers))
	for _, p := range providers {
		var cfg json.RawMessage
		if len(p.Config) > 0 {
			cfg = append(json.RawMessage(nil), p.Config...)
		}
		out = append(out, codebox.ProviderSettings{
			ID:            p.InstanceID(),
			Kind:          p.Kind,
			Name:          p.Name,
			BaseURL:       p.BaseURL,
			CredentialRef: p.CredentialRef,
			Config:        cfg,
		})
	}
	return out
}

// setupPlatformOf converts a resolved provider into its journal representation,
// preserving instance ID and plugin-owned configuration.
func setupPlatformOf(provider codebox.InferenceProvider) codebox.SetupPlatform {
	var cfg json.RawMessage
	if len(provider.Config) > 0 {
		cfg = append(json.RawMessage(nil), provider.Config...)
	}
	return codebox.SetupPlatform{
		ID:            provider.InstanceID(),
		Kind:          string(provider.Kind),
		Name:          provider.Name,
		BaseURL:       provider.BaseURL,
		CredentialRef: provider.CredentialRef,
		Config:        cfg,
	}
}

// setupProviderStoreKind returns the actual store reference used for this
// provider. Empty CredentialRef preserves the legacy fixed entry for default
// singleton instances and uses the host-bound <kind>:<host> entry for named
// custom instances.
func setupProviderStoreKind(provider codebox.InferenceProvider) codebox.CredentialKind {
	if ref := strings.TrimSpace(provider.CredentialRef); ref != "" {
		return codebox.CredentialKind(ref)
	}
	if provider.InstanceID() != string(provider.Kind) {
		if hostRef := codebox.ProviderCredentialRef(provider); codebox.ValidateProviderCredentialRef(provider, hostRef) == nil {
			return codebox.CredentialKind(hostRef)
		}
	}
	return provider.CredentialKind
}

func setupPlatformStage(ctx context.Context, w codebox.SetupWizard, in *bufio.Reader, fallback bool, j *codebox.SetupJournal, fs codebox.FS, stateDir string) ([]codebox.InferenceProvider, error) {
	reg := wizardRegistryFromContext(ctx)
	platforms := j.Platforms
	selectPlatforms := len(platforms) == 0 && len(j.CredentialKinds) == 0
	if len(platforms) == 0 && len(j.CredentialKinds) == 0 {
		// A completed install has no journal. Seed the platform choices from
		// the saved settings so re-running setup edits the existing
		// configuration instead of silently replacing it with the default.
		if us, ok := currentUserSettings(); ok && len(us.Providers) > 0 {
			for _, settings := range us.Providers {
				resolved, err := resolveWizardProviders(reg, []codebox.ProviderSettings{settings})
				if err != nil || len(resolved) == 0 {
					continue
				}
				provider := resolved[0]
				platforms = append(platforms, setupPlatformOf(provider))
				// Only mark a credential as already stored when it actually
				// exists: a removed key (or an import that never stored one)
				// must be asked again, not skipped as "already recorded".
				if provider.NoKey {
					continue
				}
				storeKind := setupProviderStoreKind(provider)
				if setupCredentialPresentFn(ctx, storeKind) {
					j.CredentialKinds = addCredentialKind(j.CredentialKinds, string(storeKind))
				}
			}
		}
	}
	if len(platforms) == 0 {
		// A journal written before #180 carries credential kinds but no
		// platform list: infer the platforms it already connected instead of
		// asking again on resume.
		for _, p := range wizardProviderOrder(reg) {
			if !p.Capabilities().RequiresAPIKey {
				continue
			}
			kind := p.Meta().ID
			if codebox.ContainsCredentialKind(j.CredentialKinds, kind) {
				entry := codebox.SetupPlatform{Kind: kind}
				if kind == string(codebox.ProviderOpenAICompatible) {
					entry.Name = codebox.DefaultOpenAICompatibleName
					entry.BaseURL = codebox.DefaultOpenAICompatibleBaseURL
				}
				platforms = append(platforms, entry)
			}
		}
	}
	choosePlatforms := func(cur []codebox.SetupPlatform) ([]codebox.SetupPlatform, error) {
		if isDefaultFunc(setupChoosePlatformsFn, chooseSetupPlatforms) {
			return chooseSetupPlatformsWithRegistry(reg, cur, in, "[1/3] Plateformes d'inférence")
		}
		return setupChoosePlatformsFn(cur, in)
	}
	if selectPlatforms {
		chosen, err := choosePlatforms(platforms)
		if err != nil {
			return nil, err
		}
		platforms = chosen
	} else if len(platforms) > 0 {
		// A resumed run must be able to revisit its platform selection
		// (#305): an interruption on a platform key must not lock the user
		// into that platform. Stored keys and the other journaled answers
		// stay untouched either way.
		var keep bool
		var err error
		if isDefaultFunc(setupResumePlatformsFn, confirmResumePlatforms) {
			keep, err = confirmResumePlatformsWithRegistry(reg, platforms, in, stateDir)
		} else {
			keep, err = setupResumePlatformsFn(platforms, in, stateDir)
		}
		if err != nil {
			return nil, err
		}
		if !keep {
			chosen, err := choosePlatforms(platforms)
			if err != nil {
				return nil, err
			}
			platforms = chosen
		}
	}
	header := func(provider codebox.InferenceProvider, fb bool) string {
		return providerKeyScreenHeaderWithRegistry(reg, provider, fb)
	}
	return setupSelectedPlatformStage(ctx, w, in, fallback, j, fs, stateDir, platforms, header)
}

// setupSelectedPlatformStage collects endpoints and missing keys for an already
// chosen provider set. The combined first run uses setupSelectedPlatformStageWithOptions
// so step [2/6] prints one checked summary line instead of leaving raw status lines on screen.
func setupSelectedPlatformStage(ctx context.Context, w codebox.SetupWizard, in *bufio.Reader, fallback bool, j *codebox.SetupJournal, fs codebox.FS, stateDir string, platforms []codebox.SetupPlatform, header func(codebox.InferenceProvider, bool) string) ([]codebox.InferenceProvider, error) {
	providers, _, err := setupSelectedPlatformStageWithOptions(ctx, w, in, fallback, j, fs, stateDir, platforms, header, false)
	return providers, err
}

func setupSelectedPlatformStageWithOptions(ctx context.Context, w codebox.SetupWizard, in *bufio.Reader, fallback bool, j *codebox.SetupJournal, fs codebox.FS, stateDir string, platforms []codebox.SetupPlatform, header func(codebox.InferenceProvider, bool) string, quietStatus bool) ([]codebox.InferenceProvider, bool, error) {
	reg := wizardRegistryFromContext(ctx)
	// Providers with dynamic endpoints or plugin-declared ConfigFields collect
	// their non-secret configuration before core resolves and validates the set.
	for i := range platforms {
		switch platforms[i].Kind {
		case string(codebox.ProviderOpenAICompatible):
			if strings.TrimSpace(platforms[i].Name) != "" && strings.TrimSpace(platforms[i].BaseURL) != "" {
				continue
			}
			resolved, err := promptProviderEndpoint(in, codebox.InferenceProvider{
				ID:      platforms[i].ID,
				Kind:    codebox.ProviderOpenAICompatible,
				Name:    platforms[i].Name,
				BaseURL: platforms[i].BaseURL,
				Config:  append(json.RawMessage(nil), platforms[i].Config...),
			})
			if err != nil {
				return nil, false, err
			}
			platforms[i].ID = resolved.InstanceID()
			platforms[i].Name = resolved.Name
			platforms[i].BaseURL = resolved.BaseURL
		case string(codebox.ProviderLocal):
			if strings.TrimSpace(platforms[i].BaseURL) != "" {
				continue
			}
			resolved, err := promptSetupLocalServer(ctx, in, platforms[i])
			if err != nil {
				return nil, false, err
			}
			platforms[i].Name = resolved.Name
			platforms[i].BaseURL = resolved.BaseURL
		default:
			if reg != nil {
				if p, perr := reg.Provider(platforms[i].Kind); perr == nil && wizardPlatformNeedsConfig(p, platforms[i]) {
					updated, cerr := promptSetupPluginConfig(ctx, p, in, platforms[i])
					if cerr != nil {
						return nil, false, cerr
					}
					platforms[i] = updated
				}
			}
		}
	}
	j.Platforms = platforms
	providers, err := resolveWizardProviders(reg, j.PlatformSettings())
	if err != nil {
		return nil, false, err
	}
	j.SetPlatforms(providers)
	if err := codebox.WriteSetupJournal(fs, stateDir, *j); err != nil {
		return nil, false, err
	}

	anyKeyAdded := false
	for index := range providers {
		provider := providers[index]
		if provider.NoKey {
			continue
		}
		stored := codebox.ContainsCredentialKind(j.CredentialKinds, string(setupProviderStoreKind(provider))) ||
			codebox.ContainsCredentialKind(j.CredentialKinds, codebox.ProviderCredentialRef(provider))
		if stored {
			if !quietStatus {
				fmt.Printf("Clé %s déjà enregistrée.\n", provider.Name)
			}
			continue
		}
		updatedProvider, verified, err := providerKeyStageWithOptions(ctx, w, in, provider, fallback, stateDir, header, quietStatus)
		if err != nil {
			return nil, anyKeyAdded, err
		}
		anyKeyAdded = true
		// The key stage can correct an OpenAI-compatible base URL after an
		// incompatible response; persist the corrected endpoint, not the one
		// the user started with.
		provider = updatedProvider
		if strings.TrimSpace(provider.CredentialRef) == "" {
			provider.CredentialRef = codebox.ProviderCredentialRef(provider)
		}
		providers[index] = provider
		// Revalidate the whole set: a corrected endpoint may collide with
		// another platform's host, which would make every later launch fail.
		if _, err := resolveWizardProviders(reg, providerSettingsOf(providers)); err != nil {
			return nil, anyKeyAdded, err
		}
		j.CredentialKinds = addCredentialKind(j.CredentialKinds, string(setupProviderStoreKind(provider)))
		if provider.Kind == codebox.ProviderOpenAICompatible {
			value := verified
			j.OpenAICompatibleVerified = &value
		}
		if entry, ok := j.PlatformByID(provider.InstanceID()); ok {
			value := verified
			entry.Verified = &value
			entry.ID = provider.InstanceID()
			entry.Name = provider.Name
			entry.BaseURL = provider.BaseURL
			entry.CredentialRef = provider.CredentialRef
			if len(provider.Config) > 0 {
				entry.Config = append(json.RawMessage(nil), provider.Config...)
			}
			for i := range j.Platforms {
				if j.Platforms[i].InstanceID() == entry.InstanceID() {
					j.Platforms[i] = entry
				}
			}
		}
		if j.StoreKind == "" {
			if store, err := w.ResolveStore(ctx); err == nil {
				j.StoreKind = store.Kind()
			}
		}
		if err := codebox.WriteSetupJournal(fs, stateDir, *j); err != nil {
			return nil, anyKeyAdded, err
		}
	}
	return providers, anyKeyAdded, nil
}

func detectSetupLocalServers(ctx context.Context) []codebox.LocalServerCandidate {
	detectCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	return detectLocalModelServersFn(detectCtx, nil)
}

func formatSetupLocalPlatformLabel(detected []codebox.LocalServerCandidate) string {
	switch len(detected) {
	case 0:
		return "Serveur local              Ollama, LM Studio, llama.cpp (localhost, sans clé)"
	case 1:
		c := detected[0]
		if len(c.Models) == 1 {
			return fmt.Sprintf("Serveur local              %s détecté (localhost:%d, 1 modèle) — sans clé", c.Name, c.Port)
		}
		if len(c.Models) > 1 {
			return fmt.Sprintf("Serveur local              %s détecté (localhost:%d, %d modèles) — sans clé", c.Name, c.Port, len(c.Models))
		}
		return fmt.Sprintf("Serveur local              %s détecté (localhost:%d) — sans clé", c.Name, c.Port)
	default:
		names := make([]string, 0, len(detected))
		for _, c := range detected {
			names = append(names, c.Name)
		}
		return fmt.Sprintf("Serveur local              %s détectés — sans clé", strings.Join(names, ", "))
	}
}

func promptSetupLocalServer(ctx context.Context, in *bufio.Reader, current codebox.SetupPlatform) (codebox.ProviderSettings, error) {
	detected := detectSetupLocalServers(ctx)
	if len(detected) == 1 {
		return codebox.ProviderSettings{
			Kind:    codebox.ProviderLocal,
			Name:    detected[0].Name,
			BaseURL: detected[0].BaseURL,
		}, nil
	}
	if wizardHuhFn() {
		if len(detected) > 1 {
			selected := detected[0].BaseURL
			options := make([]huh.Option[string], 0, len(detected)+1)
			for _, cand := range detected {
				label := fmt.Sprintf("%s — %s", cand.Name, cand.BaseURL)
				if len(cand.Models) == 1 {
					label = fmt.Sprintf("%s — %s (1 modèle)", cand.Name, cand.BaseURL)
				} else if len(cand.Models) > 1 {
					label = fmt.Sprintf("%s — %s (%d modèles)", cand.Name, cand.BaseURL, len(cand.Models))
				}
				options = append(options, huh.NewOption(label, cand.BaseURL))
			}
			options = append(options, huh.NewOption("Saisir un port ou une URL locale…", initLocalServerCustomSentinel))
			if err := huhRun(huh.NewForm(huh.NewGroup(
				huh.NewSelect[string]().
					Title("Serveur de modèles local").
					Description("Choisissez le serveur local détecté sur ce poste (Microsandbox uniquement).").
					Options(options...).
					Value(&selected),
			))); err != nil {
				if errors.Is(err, huh.ErrUserAborted) {
					return codebox.ProviderSettings{}, errSetupCancelled
				}
				return codebox.ProviderSettings{}, err
			}
			if selected != initLocalServerCustomSentinel {
				for _, cand := range detected {
					if cand.BaseURL == selected {
						return codebox.ProviderSettings{
							Kind:    codebox.ProviderLocal,
							Name:    cand.Name,
							BaseURL: cand.BaseURL,
						}, nil
					}
				}
			}
		}
		input := strings.TrimSpace(current.BaseURL)
		if input == "" {
			input = "11434"
		}
		if err := huhRun(huh.NewForm(huh.NewGroup(
			huh.NewInput().
				Title("Serveur de modèles local").
				Description("Port local (ex. 11434 pour Ollama, 1234 pour LM Studio, 8080 pour llama.cpp) ou URL http://localhost:<port>/v1.").
				Validate(func(s string) error {
					_, err := resolveInitLocalServer(ctx, s)
					return err
				}).
				Value(&input),
		))); err != nil {
			if errors.Is(err, huh.ErrUserAborted) {
				return codebox.ProviderSettings{}, errSetupCancelled
			}
			return codebox.ProviderSettings{}, err
		}
		return resolveInitLocalServer(ctx, input)
	}
	for {
		answer, ok := promptLine(in, "Port local ou URL http://localhost:<port>/v1 (ex. 11434 pour Ollama) : ")
		if !ok {
			return codebox.ProviderSettings{}, errSetupCancelled
		}
		if strings.TrimSpace(answer) == "" {
			answer = "11434"
		}
		resolved, err := resolveInitLocalServer(ctx, answer)
		if err == nil {
			return resolved, nil
		}
		fmt.Printf("%v\n", err)
		if !stdinIsTTYFn() {
			return codebox.ProviderSettings{}, err
		}
	}
}

// chooseSetupPlatforms renders the platform selection from the registered
// ProviderPlugins. The build default (OpenAI-compatible) is listed first and
// pre-checked when current is empty; at least one platform is required.
func chooseSetupPlatforms(current []codebox.SetupPlatform, in *bufio.Reader) ([]codebox.SetupPlatform, error) {
	return chooseSetupPlatformsWithRegistry(nil, current, in, "[1/3] Plateformes d'inférence")
}

func chooseSetupPlatformsWithTitle(current []codebox.SetupPlatform, in *bufio.Reader, title string) ([]codebox.SetupPlatform, error) {
	return chooseSetupPlatformsWithRegistry(nil, current, in, title)
}

func chooseSetupPlatformsWithRegistry(reg *plugins.Registry, current []codebox.SetupPlatform, in *bufio.Reader, title string) ([]codebox.SetupPlatform, error) {
	providerPlugins := wizardProviderOrder(reg)
	if len(providerPlugins) == 0 {
		return nil, fmt.Errorf("aucune plateforme d'inférence n'est enregistrée dans cette version de codebox")
	}
	hasLocalPlugin := false
	for _, p := range providerPlugins {
		if p.Meta().ID == string(codebox.ProviderLocal) {
			hasLocalPlugin = true
			break
		}
	}
	var detectedLocal []codebox.LocalServerCandidate
	if hasLocalPlugin {
		detectedLocal = detectSetupLocalServers(context.Background())
	}
	order := make([]string, 0, len(providerPlugins))
	labels := make(map[string]string, len(providerPlugins))
	byID := make(map[string]plugins.ProviderPlugin, len(providerPlugins))
	for _, p := range providerPlugins {
		id := p.Meta().ID
		order = append(order, id)
		labels[id] = wizardProviderOptionLabel(p, detectedLocal)
		byID[id] = p
	}
	defaultKinds := []string{wizardDefaultProviderID(reg)}
	if len(current) > 0 {
		defaultKinds = defaultKinds[:0]
		for _, p := range current {
			if !slices.Contains(defaultKinds, p.Kind) {
				defaultKinds = append(defaultKinds, p.Kind)
			}
		}
	}
	selected := append([]string(nil), defaultKinds...)
	if !wizardHuhFn() {
		fmt.Println(title)
		fmt.Println()
		fmt.Println("Choisissez où l'agent envoie ses demandes. Entrez les numéros séparés par des virgules pour en connecter plusieurs.")
		fmt.Println()
		for i, kind := range order {
			mark := " "
			if slices.Contains(defaultKinds, kind) {
				mark = "x"
			}
			fmt.Printf("  %d. [%s] %s\n", i+1, mark, labels[kind])
		}
		answer, ok := promptLine(in, "Plateformes (Entrée pour confirmer la sélection affichée) : ")
		if !ok {
			return nil, errSetupCancelled
		}
		answer = strings.TrimSpace(answer)
		if answer != "" {
			selected = nil
			seen := map[string]bool{}
			for _, part := range strings.Split(answer, ",") {
				token := strings.TrimSpace(part)
				var kind string
				if n, err := strconv.Atoi(token); err == nil {
					if n < 1 || n > len(order) {
						return nil, fmt.Errorf("choix invalide %q ; entrez un ou plusieurs numéros de 1 à %d", token, len(order))
					}
					kind = order[n-1]
				} else if _, ok := byID[strings.ToLower(token)]; ok {
					kind = strings.ToLower(token)
				} else {
					return nil, fmt.Errorf("choix invalide %q ; entrez un ou plusieurs numéros de 1 à %d", token, len(order))
				}
				if !seen[kind] {
					selected = append(selected, kind)
					seen[kind] = true
				}
			}
		}
	} else {
		var options []huh.Option[string]
		for _, kind := range order {
			options = append(options, huh.NewOption(labels[kind], kind))
		}
		err := huhRun(huh.NewForm(huh.NewGroup(
			keepMultiSelectCursorOnResize(huh.NewMultiSelect[string]().
				Title(title).
				Description("Plateformes d'inférence (https://github.com/etalab-ia/codebox#plateforme-et-cl%C3%A9)\nEspace : cocher ou décocher. Entrée : valider.").
				Height(len(options) + 10).
				Validate(func(values []string) error {
					if len(values) == 0 {
						return fmt.Errorf("connectez au moins une plateforme d'inférence")
					}
					return nil
				}).
				Options(options...).
				Value(&selected)),
		)))
		if errors.Is(err, huh.ErrUserAborted) {
			return nil, errSetupCancelled
		}
		if err != nil {
			return nil, err
		}
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("connectez au moins une plateforme d'inférence")
	}
	var out []codebox.SetupPlatform
	seen := map[string]bool{}
	for _, kind := range order {
		for _, chosen := range selected {
			if chosen != kind || seen[chosen] {
				continue
			}
			seen[chosen] = true
			matched := false
			for _, old := range current {
				if old.Kind != kind {
					continue
				}
				matched = true
				entry := old
				if len(old.Config) > 0 {
					entry.Config = append(json.RawMessage(nil), old.Config...)
				}
				if kind == string(codebox.ProviderLocal) && strings.TrimSpace(entry.BaseURL) == "" && len(detectedLocal) == 1 {
					entry.Name = detectedLocal[0].Name
					entry.BaseURL = detectedLocal[0].BaseURL
				}
				out = append(out, entry)
			}
			if !matched {
				entry := codebox.SetupPlatform{Kind: kind}
				if kind == string(codebox.ProviderLocal) && len(detectedLocal) == 1 {
					entry.Name = detectedLocal[0].Name
					entry.BaseURL = detectedLocal[0].BaseURL
				}
				out = append(out, entry)
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("plateforme inconnue ; choisissez parmi : %s", strings.Join(order, ", "))
	}
	return out, nil
}

// setupPlatformDisplayName maps a provider kind to the short label used in
// resume wording. An unknown kind falls back to its raw value so the message
// stays truthful.
func setupPlatformDisplayName(kind string) string {
	return setupPlatformDisplayNameWithRegistry(nil, kind)
}

func setupPlatformDisplayNameWithRegistry(reg *plugins.Registry, kind string) string {
	return wizardProviderDisplayName(reg, kind)
}

// confirmResumePlatforms asks, on a resumed run, whether to keep the platforms
// selected before the interruption or to revisit the selection (#305). A piped
// run keeps the journaled selection without asking: its next input line
// belongs to the platform key prompts (same rule as the stats consent), so
// pre-#305 scripts keep working. EOF on the line prompt also keeps the
// selection; an explicit huh abort cancels the setup.
func confirmResumePlatforms(platforms []codebox.SetupPlatform, in *bufio.Reader, stateDir string) (bool, error) {
	return confirmResumePlatformsWithRegistry(nil, platforms, in, stateDir)
}

func confirmResumePlatformsWithRegistry(reg *plugins.Registry, platforms []codebox.SetupPlatform, in *bufio.Reader, stateDir string) (bool, error) {
	if !stdinIsTTYFn() {
		return true, nil
	}
	names := make([]string, 0, len(platforms))
	for _, p := range platforms {
		names = append(names, setupPlatformDisplayNameWithRegistry(reg, p.Kind))
	}
	selection := strings.Join(names, ", ")
	if !wizardHuhFn() {
		fmt.Printf("Plateformes sélectionnées avant l'interruption : %s.\n", selection)
		for {
			answer, ok := promptLine(in, "[C]ontinuer  [M]odifier : ")
			if !ok {
				return true, nil
			}
			switch strings.ToLower(strings.TrimSpace(answer)) {
			case "", "c", "continuer":
				return true, nil
			case "m", "modifier":
				return false, nil
			default:
				fmt.Println("Réponse non reconnue.")
			}
		}
	}
	keep := true
	err := huhRun(huh.NewForm(huh.NewGroup(
		huh.NewSelect[bool]().
			Title("Reprise de la configuration").
			Description("Plateformes sélectionnées avant l'interruption : "+selection+".").
			Options(
				huh.NewOption("Continuer avec ces plateformes", true),
				huh.NewOption("Modifier la sélection", false),
			).
			Value(&keep),
	)))
	if errors.Is(err, huh.ErrUserAborted) {
		return false, cancelledSetupError(stateDir)
	}
	if err != nil {
		return false, err
	}
	return keep, nil
}

// promptProviderEndpoint collects the name and base URL of the
// OpenAI-compatible platform, proposing the built-in defaults when blank.
func promptProviderEndpoint(in *bufio.Reader, provider codebox.InferenceProvider) (codebox.InferenceProvider, error) {
	name := strings.TrimSpace(provider.Name)
	if name == "" {
		name = codebox.DefaultOpenAICompatibleName
	}
	baseURL := strings.TrimSpace(provider.BaseURL)
	if baseURL == "" {
		baseURL = codebox.DefaultOpenAICompatibleBaseURL
	}
	for {
		if wizardHuhFn() {
			if err := huhRun(huh.NewForm(huh.NewGroup(
				huh.NewInput().Title("Nom de la plateforme (ex. OpenAI Compatible, Scaleway)").Value(&name),
				huh.NewInput().Title("URL de base (ex. https://api.openai.com/v1)").Value(&baseURL),
			))); err != nil {
				if errors.Is(err, huh.ErrUserAborted) {
					return provider, errSetupCancelled
				}
				return provider, err
			}
		} else {
			answer, ok := promptLine(in, fmt.Sprintf("Nom de la plateforme [%s] : ", name))
			if !ok {
				return provider, errSetupCancelled
			}
			if strings.TrimSpace(answer) != "" {
				name = strings.TrimSpace(answer)
			}
			answer, ok = promptLine(in, fmt.Sprintf("URL de base [%s] : ", baseURL))
			if !ok {
				return provider, errSetupCancelled
			}
			if strings.TrimSpace(answer) != "" {
				baseURL = strings.TrimSpace(answer)
			}
		}
		var cfg json.RawMessage
		if len(provider.Config) > 0 {
			cfg = append(json.RawMessage(nil), provider.Config...)
		}
		resolved, err := codebox.ResolveProvider(codebox.ProviderSettings{
			ID: provider.ID, Kind: codebox.ProviderOpenAICompatible, Name: name, BaseURL: baseURL, Config: cfg,
		})
		if err == nil {
			return resolved, nil
		}
		fmt.Printf("%v\n", err)
		if !stdinIsTTYFn() {
			return provider, err
		}
	}
}

// providerStoreLine describes where the API key is saved.
func providerStoreLine(fallback bool) string {
	if fallback {
		return "La clé est enregistrée dans un fichier de ce poste, lisible par votre seul compte, jamais dans vos projets."
	}
	return "La clé est enregistrée dans le trousseau de ce poste, jamais dans vos projets."
}

// providerKeyScreenHeader is the [1/3] screen for one platform.
func providerKeyScreenHeader(provider codebox.InferenceProvider, fallback bool) string {
	return providerKeyScreenHeaderWithRegistry(nil, provider, fallback)
}

// providerKeyPrompt labels the masked input; the typed value is never echoed.
func providerKeyPrompt(_ codebox.InferenceProvider) string {
	return "Collez votre clé (elle ne s'affiche pas) : "
}

// providerRejectedMessage explains a refused key for the platform.
func providerRejectedMessage(provider codebox.InferenceProvider, detail string) string {
	switch provider.Kind {
	case codebox.ProviderMistral:
		return fmt.Sprintf("Mistral AI a refusé cette clé (%s). Vérifiez qu'elle est complète, sans espace, ou créez-en une nouvelle : https://console.mistral.ai", detail)
	default:
		return fmt.Sprintf("%s a refusé cette clé (%s). Vérifiez qu'elle est complète et active.", provider.Name, detail)
	}
}

// providerUnreachableMessage distinguishes a network or proxy failure from a
// refusal.
func providerUnreachableMessage(provider codebox.InferenceProvider) string {
	return fmt.Sprintf("%s ne répond pas. Vérifiez votre connexion, votre proxy ou l'URL de base.", provider.Name)
}

// providerEnvKeyStage proposes a provider key found in its environment variable
// (e.g. OPENAI_COMPATIBLE_API_KEY) (#308). Priority: a key already recorded in
// the setup journal wins without any proposal (providerKeyStage is not called
// then); the environment is only consulted when a key must be entered. The
// variable's value is NEVER printed. The key is validated through the same
// probe as a typed key, and nothing is stored before an explicit storage
// agreement. handled=false means the manual key loop must run (no variable, or
// the user prefers another key). A piped run skips the proposal entirely: its
// next input line belongs to the key prompt and no agreement may be assumed.
func providerEnvKeyStage(ctx context.Context, w codebox.SetupWizard, in *bufio.Reader, provider codebox.InferenceProvider, fallback bool, stateDir string) (handled, verified bool, err error) {
	return providerEnvKeyStageWithOptions(ctx, w, in, provider, fallback, stateDir, false)
}

func providerEnvKeyStageWithOptions(ctx context.Context, w codebox.SetupWizard, in *bufio.Reader, provider codebox.InferenceProvider, fallback bool, stateDir string, quietStatus bool) (handled, verified bool, err error) {
	if !stdinIsTTYFn() || strings.TrimSpace(provider.APIKeyEnv) == "" {
		return false, false, nil
	}
	key := strings.TrimSpace(os.Getenv(provider.APIKeyEnv))
	if key == "" {
		return false, false, nil
	}
	use, err := providerEnvKeyChoice(in, provider)
	if err != nil {
		return true, false, err
	}
	if !use {
		return false, false, nil
	}
	for {
		probe, err := w.ValidateProviderCredential(ctx, provider, key)
		if err != nil {
			return true, false, err
		}
		if probe.Rejected {
			fmt.Println(providerRejectedMessage(provider, probe.Detail))
			fmt.Println()
			return false, false, nil
		}
		if probe.Incompatible {
			fmt.Printf("La réponse de %s n'est pas un catalogue de modèles compatible OpenAI. (%s)\n\n", provider.Name, probe.Detail)
			return false, false, nil
		}
		if !probe.Unreachable {
			verified = true
		}
		if probe.Unreachable {
			fmt.Printf("%s (%s)\n", providerUnreachableMessage(provider), probe.Detail)
			retry, abort := credentialRetryChoice(in, providerUnreachableMessage(provider))
			if abort {
				recordSetupAbandon(stateDir, "credentials")
				return true, false, cancelledSetupError(stateDir)
			}
			if retry {
				fmt.Println()
				continue
			}
		}
		break
	}
	if _, err := w.ResolveStore(ctx); err != nil {
		return true, false, err
	}
	store, err := confirmProviderEnvKeyStorage(in, fallback)
	if err != nil {
		return true, false, err
	}
	if !store {
		return false, false, nil
	}
	if err := w.PutCredential(ctx, setupProviderStoreKind(provider), key); err != nil {
		return true, false, err
	}
	if !quietStatus {
		if verified {
			fmt.Println("✅ Clé valide.")
		} else {
			fmt.Println("Clé enregistrée sans vérification.")
		}
	}
	return true, verified, nil
}

// providerEnvKeyChoice asks whether to use the environment variable's value or
// type another key. Only the variable's NAME is shown, never its value.
func providerEnvKeyChoice(in *bufio.Reader, provider codebox.InferenceProvider) (bool, error) {
	if wizardHuhFn() {
		use := true
		err := huhRun(huh.NewForm(huh.NewGroup(
			huh.NewSelect[bool]().
				Title(fmt.Sprintf("Clé %s trouvée", provider.Name)).
				Description(fmt.Sprintf("Une clé est disponible dans la variable d'environnement %s. Elle ne sera jamais affichée.", provider.APIKeyEnv)).
				Options(
					huh.NewOption("Utiliser cette clé", true),
					huh.NewOption("Saisir une autre clé", false),
				).
				Value(&use),
		)))
		if errors.Is(err, huh.ErrUserAborted) {
			return false, nil
		}
		return use, err
	}
	fmt.Printf("Une clé %s est disponible dans la variable d'environnement %s (sa valeur n'est pas affichée).\n", provider.Name, provider.APIKeyEnv)
	for {
		answer, ok := promptLine(in, "[U]tiliser cette clé  [S]aisir une autre clé : ")
		if !ok {
			return false, nil
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "", "u", "utiliser", "o", "y":
			return true, nil
		case "s", "saisir", "n":
			return false, nil
		default:
			fmt.Println("Réponse non reconnue.")
		}
	}
}

// confirmProviderEnvKeyStorage asks the explicit agreement required before an
// environment-provided key is persisted (#308). Enter means yes; EOF or a
// refusal falls back to typing another key, never to a silent storage.
func confirmProviderEnvKeyStorage(in *bufio.Reader, fallback bool) (bool, error) {
	question := "Enregistrer cette clé dans le trousseau de ce poste ?"
	if fallback {
		question = "Enregistrer cette clé dans un fichier de ce poste, lisible par votre seul compte ?"
	}
	if wizardHuhFn() {
		store, err := huhConfirm(question, "", true)
		if errors.Is(err, huh.ErrUserAborted) {
			return false, nil
		}
		return store, err
	}
	for {
		answer, ok := promptLine(in, question+" [O/n] ")
		if !ok {
			return false, nil
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "", "o", "oui", "y", "yes":
			return true, nil
		case "n", "non":
			return false, nil
		default:
			fmt.Println("Réponse non reconnue.")
		}
	}
}

// providerKeyStage runs the masked-key loop for one platform: validate,
// explain, re-ask on a refusal, offer retry or continue on an unreachable
// endpoint. It returns whether the stored key passed validation.
func providerKeyStage(ctx context.Context, w codebox.SetupWizard, in *bufio.Reader, provider codebox.InferenceProvider, fallback bool, stateDir string) (codebox.InferenceProvider, bool, error) {
	return providerKeyStageWithOptions(ctx, w, in, provider, fallback, stateDir, providerKeyScreenHeader, false)
}

func providerKeyStageWithHeader(ctx context.Context, w codebox.SetupWizard, in *bufio.Reader, provider codebox.InferenceProvider, fallback bool, stateDir string, header func(codebox.InferenceProvider, bool) string) (codebox.InferenceProvider, bool, error) {
	return providerKeyStageWithOptions(ctx, w, in, provider, fallback, stateDir, header, false)
}

func splitKeyScreenHeader(raw string) (string, string) {
	trimmed := strings.TrimSpace(raw)
	title, rest, ok := strings.Cut(trimmed, "\n")
	if !ok {
		return trimmed, ""
	}
	return strings.TrimSpace(title), strings.TrimSpace(rest)
}

func providerKeyStageWithOptions(ctx context.Context, w codebox.SetupWizard, in *bufio.Reader, provider codebox.InferenceProvider, fallback bool, stateDir string, header func(codebox.InferenceProvider, bool) string, quietStatus bool) (codebox.InferenceProvider, bool, error) {
	if strings.TrimSpace(provider.CredentialRef) == "" {
		provider.CredentialRef = codebox.ProviderCredentialRef(provider)
	}
	handled, verified, err := providerEnvKeyStageWithOptions(ctx, w, in, provider, fallback, stateDir, quietStatus)
	if handled {
		return provider, verified, err
	}
	if !wizardHuhFn() {
		fmt.Println(header(provider, fallback))
	}
	if _, err := w.ResolveStore(ctx); err != nil {
		return provider, false, err
	}
	notice := ""
	for {
		var key string
		if wizardHuhFn() {
			title, body := splitKeyScreenHeader(header(provider, fallback))
			if title == "" {
				title = "Clé " + provider.Name
			}
			descParts := make([]string, 0, 3)
			if body != "" {
				descParts = append(descParts, body)
			}
			if notice != "" {
				descParts = append(descParts, notice)
			}
			descParts = append(descParts, "L'entrée est masquée. Laissez vide pour annuler.")
			value, err := huhSecret(title, strings.Join(descParts, "\n\n"))
			if err != nil && !errors.Is(err, huh.ErrUserAborted) {
				return provider, false, err
			}
			key = value
			notice = ""
		} else {
			value, ok := promptSecret(in, providerKeyPrompt(provider))
			if !ok {
				recordSetupAbandon(stateDir, "credentials")
				return provider, false, cancelledSetupError(stateDir)
			}
			key = value
		}
		if key == "" {
			recordSetupAbandon(stateDir, "credentials")
			return provider, false, cancelledSetupError(stateDir)
		}
		probe, err := w.ValidateProviderCredential(ctx, provider, key)
		if err != nil {
			return provider, false, err
		}
		if probe.Rejected {
			msg := providerRejectedMessage(provider, probe.Detail)
			if wizardHuhFn() {
				notice = msg
			} else {
				fmt.Println(msg)
				fmt.Println()
			}
			continue
		}
		if probe.Incompatible {
			msg := fmt.Sprintf("La réponse de %s n'est pas un catalogue de modèles compatible OpenAI. Vérifiez l'URL de base (elle doit pointer vers la racine de l'API, par exemple https://api.scaleway.ai/v1). (%s)", provider.Name, probe.Detail)
			if wizardHuhFn() {
				notice = msg
			} else {
				fmt.Printf("%s\n\n", msg)
			}
			if provider.Kind == codebox.ProviderOpenAICompatible {
				updated, uerr := promptProviderEndpoint(in, provider)
				if uerr != nil {
					return provider, false, uerr
				}
				provider = updated
				if provider.Kind == codebox.ProviderOpenAICompatible && strings.TrimSpace(provider.CredentialRef) == "" {
					provider.CredentialRef = codebox.ProviderCredentialRef(provider)
				}
				if !wizardHuhFn() {
					fmt.Println(header(provider, fallback))
				}
			}
			continue
		}
		if probe.Unreachable {
			if !wizardHuhFn() {
				fmt.Printf("%s (%s)\n", providerUnreachableMessage(provider), probe.Detail)
			}
			retry, abort := credentialRetryChoice(in, providerUnreachableMessage(provider))
			if abort {
				recordSetupAbandon(stateDir, "credentials")
				return provider, false, cancelledSetupError(stateDir)
			}
			if retry {
				if !wizardHuhFn() {
					fmt.Println()
				}
				continue
			}
		}
		if err := w.PutCredential(ctx, setupProviderStoreKind(provider), key); err != nil {
			return provider, false, err
		}
		verified := !probe.Unreachable
		if !quietStatus {
			if probe.Unreachable {
				fmt.Println("Clé enregistrée sans vérification.")
			} else {
				fmt.Println("✅ Clé valide.")
			}
		}
		return provider, verified, nil
	}
}

func setupCompletionMessage() string {
	return "Configuration terminée.\n\nÉtape suivante, dans le dossier d'un projet :\n  cd mon-projet\n  codebox\n\nVérifier l'installation à tout moment : codebox setup doctor"
}

// userSettingsPathOrEmpty is the settings path, or "" when it cannot be
// resolved (the consent read then reports "not asked").
func userSettingsPathOrEmpty() string {
	path, err := codebox.UserSettingsPath()
	if err != nil {
		return ""
	}
	return path
}

func runSetupIdentityForm(fields []huh.Field) error {
	if len(fields) == 0 {
		return nil
	}
	return huhRun(huh.NewForm(huh.NewGroup(fields...)))
}

func setupRuntimeSummary(preflight codebox.SetupPreflight) string {
	if preflight.RuntimeInstalled {
		return "La sandbox est déjà installée. codebox la vérifiera et la réutilisera, sans téléchargement."
	}
	return "codebox téléchargera et vérifiera la sandbox si aucune installation valide n'est disponible.\nLa préparation au premier lancement se fait en trois temps : téléchargement, installation, puis démarrage. La durée dépend de votre connexion ; le contrôle bloque sous 1 Go libre."
}

func identityPrompt(title, current string) string {
	if strings.TrimSpace(current) == "" {
		return title + " : "
	}
	return title + " [" + current + "] : "
}

func addCredentialKind(kinds []string, kind string) []string {
	if !codebox.ContainsCredentialKind(kinds, kind) {
		return append(kinds, kind)
	}
	return kinds
}

func hostGitIdentity() (string, string) {
	read := func(key string) string {
		value, err := exec.Command("git", "config", "--global", "--get", key).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(value))
	}
	return read("user.name"), read("user.email")
}

var hostGitIdentityFn = hostGitIdentity

func setupModelLabel(ref string) string {
	id := ref
	if builtin, ok := core.ParseBuiltinModelRef(ref); ok {
		if codebox.ProviderKind(builtin.ProviderKind) != codebox.ProviderOpenAICompatible {
			return builtin.ModelID
		}
		id = builtin.ModelID
	}
	prefix := string(codebox.ProviderOpenAICompatible) + "/"
	for _, model := range codebox.DefaultOpenAICompatibleModels() {
		if id == model.ID || id == model.OpenCodeID || ref == model.Ref() || ref == prefix+model.ID {
			return model.Name
		}
	}
	return id
}

func currentUserSettings() (codebox.UserSettings, bool) {
	path, err := codebox.UserSettingsPath()
	if err != nil {
		return codebox.UserSettings{}, false
	}
	us, err := codebox.ReadUserSettings(codebox.DefaultFS, path)
	if err != nil {
		return codebox.UserSettings{}, false
	}
	return us, true
}

func defaultSetupModelIDs() []string {
	var ids []string
	for _, model := range codebox.DefaultOpenAICompatibleModels() {
		if model.Default {
			ids = append(ids, model.Ref())
		}
	}
	return ids
}

func setupModelIDsWithLegacyDefault(model string) []string {
	ids := defaultSetupModelIDs()
	model = canonicalSetupModelRef(model)
	prefix := string(codebox.ProviderOpenAICompatible) + "/"
	if model == "" || !strings.HasPrefix(model, prefix) || setupModelEnabled(model, ids) {
		return ids
	}
	return append(ids, model)
}

func defaultSetupModel() string {
	for _, model := range codebox.DefaultOpenAICompatibleModels() {
		if model.Default {
			return model.Ref()
		}
	}
	return ""
}

// reconcileSetupModelsForProviders drops selections whose platform was removed
// and replaces defaults belonging to removed managed platforms. An unmanaged
// default remains valid outside the managed selection. An empty result requires
// an explicit model answer; it must never be persisted as a stale provider
// configuration alongside other providers (#305).
func providerInstanceModelRef(provider codebox.InferenceProvider, modelID string) string {
	return core.FormatModelRef(provider.InstanceID(), modelID)
}

// providerInstanceModelID extracts the model ID from raw when raw belongs to
// provider. Custom instances match strictly on "<instanceID>/"; the default
// "openai-compatible" instance matches "<instanceID>/" plus bare legacy IDs
// that do not start with any other configured instance's prefix.
func providerInstanceModelID(raw string, provider codebox.InferenceProvider, allProviders []codebox.InferenceProvider) (string, bool) {
	instID := provider.InstanceID()
	target := core.ProviderTarget{
		InstanceID:  instID,
		Kind:        string(provider.Kind),
		AcceptsBare: provider.Kind == codebox.ProviderOpenAICompatible && instID == string(codebox.ProviderOpenAICompatible),
	}
	ref, ok := core.MatchModelRefForInstance(raw, target, providerTargets(allProviders))
	if !ok {
		return "", false
	}
	return ref.ModelID, true
}

func setupModelRefManagedForProviders(model string, providers []codebox.InferenceProvider) bool {
	if setupModelRefManaged(model) {
		return true
	}
	parsed, err := core.ParseStrictModelRef(model)
	if err != nil {
		return false
	}
	for _, p := range providers {
		if id := p.InstanceID(); id != "" && parsed.InstanceID == id {
			return true
		}
	}
	return false
}

func reconcileSetupModelsForProviders(providers []codebox.InferenceProvider, current []string, currentDefault string) ([]string, string) {
	targets := providerTargets(providers)
	models := make([]string, 0, len(current))
	for _, ref := range current {
		if _, ok := core.ResolveModelRef(ref, targets); ok {
			models = append(models, ref)
		}
	}
	if len(models) == 0 {
		return nil, ""
	}
	useDefaultOpenAI := hasDefaultOpenAICompatibleProvider(providers)
	model := currentDefault
	if useDefaultOpenAI {
		for _, p := range providers {
			if isDefaultOpenAICompatibleProvider(p) {
				if _, ok := providerInstanceModelID(currentDefault, p, providers); ok {
					model = canonicalSetupModelRef(currentDefault)
				}
				break
			}
		}
	}
	if model == "" || (setupModelRefManagedForProviders(model, providers) && !setupModelEnabled(model, models)) {
		model = setupModelRefForSelectedWithProviders(providers, models[0])
	}
	return models, model
}

func setupModelRefManaged(model string) bool {
	_, ok := core.ParseBuiltinModelRef(model)
	return ok
}

func setupModelEnabled(model string, ids []string) bool {
	if containsString(ids, model) {
		return true
	}
	model = canonicalSetupModelRef(model)
	id := model
	if builtin, ok := core.ParseBuiltinModelRef(model); ok {
		if codebox.ProviderKind(builtin.ProviderKind) != codebox.ProviderOpenAICompatible {
			return containsString(ids, model) || containsString(ids, builtin.ModelID)
		}
		id = builtin.ModelID
	}
	for _, choice := range codebox.DefaultOpenAICompatibleModels() {
		if choice.Ref() == model && (containsString(ids, choice.Ref()) || containsString(ids, choice.ID)) {
			return true
		}
	}
	return containsString(ids, id) || containsString(ids, core.FormatModelRef(string(codebox.ProviderOpenAICompatible), id))
}

func canonicalSetupModelRef(model string) string {
	prefix := string(codebox.ProviderOpenAICompatible) + "/"
	for _, choice := range codebox.DefaultOpenAICompatibleModels() {
		if model == choice.ID || model == choice.OpenCodeID || model == prefix+choice.ID || model == choice.Ref() {
			return choice.Ref()
		}
	}
	if model == "" || strings.Contains(model, "/") {
		return model
	}
	return prefix + model
}

func canonicalSetupModelID(id string) string {
	prefix := string(codebox.ProviderOpenAICompatible) + "/"
	for _, choice := range codebox.DefaultOpenAICompatibleModels() {
		if id == choice.ID || id == choice.OpenCodeID || id == choice.Ref() || id == prefix+choice.ID {
			return choice.ID
		}
	}
	return strings.TrimPrefix(id, prefix)
}

func setupModelRef(id string) string {
	for _, choice := range codebox.DefaultOpenAICompatibleModels() {
		if choice.ID == id {
			return choice.Ref()
		}
	}
	return core.FormatModelRef(string(codebox.ProviderOpenAICompatible), id)
}

// setupModelRefForSelectedWithProviders returns the reference to store as
// default for a selected settings entry, preserving configured provider
// instance prefixes (e.g. "openrouter/gpt-4.1") while canonicalizing bare
// entries for the default OpenAI-compatible provider.
func setupModelRefForSelectedWithProviders(providers []codebox.InferenceProvider, id string) string {
	if parsed, ok := core.ResolveModelRef(id, providerTargets(providers)); ok {
		ref := parsed.String()
		for _, provider := range providers {
			if provider.InstanceID() == parsed.InstanceID && isDefaultOpenAICompatibleProvider(provider) {
				return canonicalSetupModelRef(ref)
			}
		}
		return ref
	}
	if builtin, ok := core.ParseBuiltinModelRef(id); ok {
		if codebox.ProviderKind(builtin.ProviderKind) == codebox.ProviderOpenAICompatible {
			return canonicalSetupModelRef(builtin.String())
		}
		return builtin.String()
	}
	if hasDefaultOpenAICompatibleProvider(providers) {
		return setupModelRef(id)
	}
	return core.FormatModelRef(string(codebox.ProviderOpenAICompatible), id)
}

func parseSetupModelIDs(input string) []string {
	var ids []string
	seen := map[string]bool{}
	for _, raw := range strings.Split(input, ",") {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if builtin, ok := core.ParseBuiltinModelRef(id); ok {
			if codebox.ProviderKind(builtin.ProviderKind) == codebox.ProviderOpenAICompatible {
				id = canonicalSetupModelRef(builtin.String())
			} else {
				id = builtin.String()
			}
		} else {
			id = canonicalSetupModelRef(id)
		}
		if id != "" && !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	return ids
}

func providersContain(providers []codebox.InferenceProvider, kind codebox.ProviderKind) bool {
	for _, provider := range providers {
		if provider.Kind == kind {
			return true
		}
	}
	return false
}

// resolveSetupCatalogueCredentialRef keeps an explicit custom reference
// authoritative, but uses a newly stored OpenAI-compatible credential before
// final apply. Without this setup-scoped fallback, a declined
// OPENAI_COMPATIBLE_API_KEY would still be used for catalogue discovery until
// SaveSettings ran (#308).
func resolveSetupCatalogueCredentialRef() string {
	return resolveSetupCatalogueCredentialRefAt(resolveProjectRootForAux())
}

func resolveSetupCatalogueCredentialRefAt(projectRoot string) string {
	defaultProvider := defaultOpenAICompatibleProvider()
	ref := strings.TrimSpace(resolveCredentialRef(projectRoot))
	if ref != "" {
		// Honor an explicit CODEBOX_CREDENTIAL_REF override (validated downstream
		// so a mismatched host fails closed) and any saved ref that targets the
		// default host; ignore stale refs belonging to a different custom host.
		if strings.TrimSpace(os.Getenv("CODEBOX_CREDENTIAL_REF")) != "" || codebox.ValidateProviderCredentialRef(defaultProvider, ref) == nil {
			return ref
		}
		ref = ""
	}
	j, err := codebox.ReadSetupJournal(codebox.DefaultFS, codebox.DefaultStateDir())
	if err == nil {
		if entry, ok := j.Platform(codebox.ProviderOpenAICompatible); ok {
			entryRef := strings.TrimSpace(entry.CredentialRef)
			if entryRef != "" && codebox.ValidateProviderCredentialRef(defaultProvider, entryRef) == nil && codebox.ContainsCredentialKind(j.CredentialKinds, entryRef) {
				return entryRef
			}
		}
		defaultRef := string(codebox.CredentialOpenAICompatible) + ":" + codebox.DefaultOpenAICompatibleHost
		if codebox.ContainsCredentialKind(j.CredentialKinds, defaultRef) {
			return defaultRef
		}
		if codebox.ContainsCredentialKind(j.CredentialKinds, string(codebox.CredentialOpenAICompatible)) {
			return string(codebox.CredentialOpenAICompatible)
		}
	}
	return ref
}

var setupModelCatalogueFn = func() (codebox.Catalogue, bool, error) {
	apiKey, err := resolveOpenAICompatibleKeyForCredentialRef(resolveSetupCatalogueCredentialRef())
	if err != nil {
		return codebox.Catalogue{}, false, err
	}
	cache := codebox.CatalogueCache{
		FS:  codebox.DefaultFS,
		Dir: codebox.DefaultStateDir(),
		Fetch: func(ctx context.Context) (codebox.Catalogue, error) {
			return catalogueModelFetchFn(ctx, nil, apiKey, codebox.DefaultOpenAICompatibleCatalogueURL())
		},
	}
	return cache.Load(context.Background())
}

// setupModelChoice is one selectable model, from any configured platform.
type setupModelChoice struct {
	Provider    codebox.ProviderKind
	InstanceID  string
	ID          string
	RefID       string
	Name        string
	Description string
	Default     bool
	Curated     bool
	Group       string
}

func (c setupModelChoice) providerPrefix() string {
	if id := strings.TrimSpace(c.InstanceID); id != "" {
		return id
	}
	return string(c.Provider)
}

// Ref is the OpenCode/v3 model reference and the picker's identity.
func (c setupModelChoice) Ref() string {
	return c.providerPrefix() + "/" + c.RefID
}

// openAICompatibleSetupChoices converts the default curated OpenAI-compatible set.
func openAICompatibleSetupChoices() []setupModelChoice {
	curated := codebox.DefaultOpenAICompatibleModels()
	out := make([]setupModelChoice, 0, len(curated))
	for _, choice := range curated {
		out = append(out, setupModelChoice{
			Provider: codebox.ProviderOpenAICompatible, InstanceID: string(codebox.ProviderOpenAICompatible),
			ID: choice.ID, RefID: choice.OpenCodeID,
			Name: choice.Name, Description: choice.Description, Default: choice.Default, Curated: true,
		})
	}
	return out
}

// setupProviderCatalogueFn loads the catalogue of one explicit platform.
// Tests inject their own loader.
var setupProviderCatalogueFn = defaultSetupProviderCatalogue

func defaultSetupProviderCatalogue(provider codebox.InferenceProvider) ([]codebox.CatalogueModel, error) {
	return fetchWizardProviderCatalogueCore(context.Background(), nil, provider)
}

// setupModelPicker carries the model screen's state across the two huh
// forms (#445): the multi-select of available models, then the single-select
// of the default among the chosen ones. It keeps the same fields the former
// bespoke Bubble Tea program exposed, so promptSetupModels and the test seam
// are unchanged; only the rendering moved to the shared huh design.
type setupModelPicker struct {
	choices         []setupModelChoice
	selected        map[string]bool
	unavailable     map[string]bool
	defaultModel    string
	externalDefault bool
	stepPrefix      string
	done            bool
}

func (m setupModelPicker) isAvailable(ref string) bool {
	return !m.unavailable[ref]
}

func (m setupModelPicker) selectedCount() int {
	count := 0
	for ref, selected := range m.selected {
		if selected && m.isAvailable(ref) {
			count++
		}
	}
	return count
}

func (m setupModelPicker) firstSelectedRef() string {
	for _, choice := range m.choices {
		if m.selected[choice.Ref()] && m.isAvailable(choice.Ref()) {
			return choice.Ref()
		}
	}
	return ""
}

// setupModelOptions builds the multi-select options: one per available
// model, labelled with its platform group so the list reads like the former
// grouped view. Unavailable models are omitted rather than shown greyed —
// they cannot be chosen, and the catalogue outage path already keeps the
// prior selection upstream.
func setupModelOptions(picker setupModelPicker) []huh.Option[string] {
	options := make([]huh.Option[string], 0, len(picker.choices))
	for _, choice := range picker.choices {
		if !picker.isAvailable(choice.Ref()) {
			continue
		}
		label := choice.Name
		if choice.Group != "" {
			label = choice.Group + " — " + label
		}
		if choice.Description != "" {
			label += " : " + choice.Description
		}
		options = append(options, huh.NewOption(label, choice.Ref()))
	}
	return options
}

// setupDefaultOptions builds the default-model single-select from the
// currently selected refs, in choice order. An external (unmanaged) default
// is offered first so it can be kept with Enter, matching the former view's
// "conservé avec Entrée" line.
func setupDefaultOptions(picker setupModelPicker) []huh.Option[string] {
	var options []huh.Option[string]
	if picker.externalDefault && picker.defaultModel != "" {
		options = append(options, huh.NewOption(picker.defaultModel+" (hors catalogue, conservé)", picker.defaultModel))
	}
	for _, choice := range picker.choices {
		if picker.selected[choice.Ref()] && picker.isAvailable(choice.Ref()) {
			label := choice.Name
			if choice.Group != "" {
				label = choice.Group + " — " + label
			}
			options = append(options, huh.NewOption(label, choice.Ref()))
		}
	}
	return options
}

// setupModelPickerRun renders the model screen through the shared huh design
// (#445): a multi-select of available models, then a single-select of the
// default among the chosen ones. It is a var so tests can stub the whole
// screen, the same seam the former Bubble Tea program exposed.
var setupModelPickerRun = func(initial setupModelPicker) (setupModelPicker, error) {
	picker := initial
	available := setupModelOptions(picker)
	if len(available) == 0 {
		return picker, fmt.Errorf("aucun modèle sélectionné n'est disponible dans les catalogues")
	}
	selectedRefs := make([]string, 0, len(picker.selected))
	for _, option := range available {
		if picker.selected[option.Value] {
			selectedRefs = append(selectedRefs, option.Value)
		}
	}
	description := "Choisissez les modèles que l'agent pourra utiliser. Vous pourrez passer de l'un à l'autre pendant une session avec /models.\n" +
		"Espace ou x pour cocher/décocher ; Entrée pour valider la liste."
	if picker.externalDefault && picker.defaultModel != "" {
		description += "\nModèle actuel hors catalogue : " + picker.defaultModel + " (conservé si vous ne choisissez pas d'autre défaut)."
	}
	prefix := picker.stepPrefix
	if prefix == "" {
		prefix = "[2/3]"
	}
	err := huhRun(huh.NewForm(huh.NewGroup(
		keepMultiSelectCursorOnResize(huh.NewMultiSelect[string]().
			Title(prefix + " Sélection des modèles à utiliser").
			Description(description).
			Height(len(available) + 10).
			Filterable(true).
			Validate(func(values []string) error {
				if len(values) == 0 {
					return fmt.Errorf("sélectionnez au moins un modèle")
				}
				return nil
			}).
			Options(available...).
			Value(&selectedRefs)),
	)))
	if err != nil {
		return picker, err
	}
	picker.selected = map[string]bool{}
	for _, ref := range selectedRefs {
		picker.selected[ref] = true
	}
	if picker.selectedCount() == 0 {
		return picker, fmt.Errorf("sélectionnez au moins un modèle disponible")
	}
	// The default must be one of the chosen models, except a valid external
	// (unmanaged) default: it is intentionally absent from picker.selected and
	// must stay preselected so confirming both screens with Enter keeps it.
	defaultOptions := setupDefaultOptions(picker)
	defaultRef := picker.defaultModel
	keepExternal := picker.externalDefault && defaultRef != ""
	if !keepExternal && (!picker.selected[defaultRef] || !picker.isAvailable(defaultRef)) {
		defaultRef = picker.firstSelectedRef()
	}
	if len(defaultOptions) > 1 || picker.externalDefault {
		err = huhRun(huh.NewForm(huh.NewGroup(
			huh.NewSelect[string]().
				Title(prefix + " Modèle par défaut").
				Description("Le modèle utilisé au démarrage d'une session. Les autres restent accessibles avec /models.").
				Options(defaultOptions...).
				Value(&defaultRef),
		)))
		if err != nil {
			return picker, err
		}
	}
	picker.defaultModel = defaultRef
	// The external flag survives only while the external ref is the chosen
	// default; picking a catalogue model clears it, like the former ←/→.
	picker.externalDefault = picker.externalDefault && defaultRef == initial.defaultModel
	picker.done = true
	return picker, nil
}

func promptSetupModels(providers []codebox.InferenceProvider, current []string, currentDefault string) ([]string, string, bool, error) {
	return promptSetupModelsWithPrefixContext(context.Background(), providers, current, currentDefault, "[2/3]", false)
}

func promptSetupModelsWithContext(ctx context.Context, providers []codebox.InferenceProvider, current []string, currentDefault string) ([]string, string, bool, error) {
	return promptSetupModelsWithPrefixContext(ctx, providers, current, currentDefault, "[2/3]", false)
}

func promptSetupModelsWithPrefix(providers []codebox.InferenceProvider, current []string, currentDefault, stepPrefix string, selectAllDefaultByDefault bool) ([]string, string, bool, error) {
	return promptSetupModelsWithPrefixContext(context.Background(), providers, current, currentDefault, stepPrefix, selectAllDefaultByDefault)
}

func promptSetupModelsWithPrefixContext(ctx context.Context, providers []codebox.InferenceProvider, current []string, currentDefault, stepPrefix string, selectAllDefaultByDefault bool) ([]string, string, bool, error) {
	reg := wizardRegistryFromContext(ctx)
	var choices []setupModelChoice
	unavailable := map[string]bool{}
	var defaultOpenAIProvider codebox.InferenceProvider
	defaultOpenAICompatConfigured := false
	for _, provider := range providers {
		if isDefaultOpenAICompatibleProvider(provider) {
			defaultOpenAIProvider = provider
			defaultOpenAICompatConfigured = true
		}
	}
	if defaultOpenAICompatConfigured {
		catalogue, fresh, catalogueErr := setupModelCatalogueFn()
		catalogueUsable := catalogueErr == nil && fresh
		curated := openAICompatibleSetupChoices()
		seenOpenAI := map[string]bool{}
		for _, choice := range curated {
			choice.Group = codebox.DefaultOpenAICompatibleName
			choice.InstanceID = defaultOpenAIProvider.InstanceID()
			seenOpenAI[choice.ID] = true
			seenOpenAI[choice.RefID] = true
			if catalogueUsable {
				if _, ok := catalogue.Find(choice.ID); !ok {
					unavailable[choice.Ref()] = true
				}
			}
			choices = append(choices, choice)
		}
		if catalogueUsable {
			for _, model := range catalogue.Models {
				if model.ID == "" || seenOpenAI[model.ID] {
					continue
				}
				if model.Type != "" && model.Type != "text-generation" {
					continue
				}
				seenOpenAI[model.ID] = true
				choices = append(choices, setupModelChoice{
					Provider:   codebox.ProviderOpenAICompatible,
					InstanceID: defaultOpenAIProvider.InstanceID(),
					ID:         model.ID,
					RefID:      model.ID,
					Name:       model.ID,
					Group:      codebox.DefaultOpenAICompatibleName,
				})
			}
		}
		saved := append([]string(nil), current...)
		if _, ok := providerInstanceModelID(currentDefault, defaultOpenAIProvider, providers); ok {
			saved = append(saved, canonicalSetupModelRef(currentDefault))
		}
		for _, raw := range saved {
			id, ok := providerInstanceModelID(raw, defaultOpenAIProvider, providers)
			if !ok || id == "" || seenOpenAI[id] {
				continue
			}
			seenOpenAI[id] = true
			choices = append(choices, setupModelChoice{
				Provider: codebox.ProviderOpenAICompatible, InstanceID: defaultOpenAIProvider.InstanceID(),
				ID: id, RefID: id, Name: "Modèle actuel",
				Description: id + " (conservé depuis les réglages existants)", Group: codebox.DefaultOpenAICompatibleName,
			})
		}
		if !catalogueUsable {
			fmt.Printf("Catalogue %s indisponible : sélection par défaut conservée.\n", codebox.DefaultOpenAICompatibleName)
		}
	}
	for _, provider := range providers {
		if isDefaultOpenAICompatibleProvider(provider) {
			continue
		}
		instID := provider.InstanceID()
		savedIDsForProvider := func() []string {
			var ids []string
			for _, raw := range current {
				if id, ok := providerInstanceModelID(raw, provider, providers); ok && !containsString(ids, id) {
					ids = append(ids, id)
				}
			}
			return ids
		}
		models, err := fetchWizardProviderCatalogue(ctx, reg, provider)
		if err != nil {
			fmt.Printf("Catalogue %s indisponible : sélection actuelle conservée.\n", provider.Name)
			ids := savedIDsForProvider()
			if defID, ok := providerInstanceModelID(currentDefault, provider, providers); ok && !containsString(ids, defID) {
				ids = append(ids, defID)
			}
			for _, id := range ids {
				choices = append(choices, setupModelChoice{
					Provider: provider.Kind, InstanceID: instID, ID: id, RefID: id, Name: id,
					Description: "conservé depuis les réglages existants", Group: provider.Name,
				})
			}
			continue
		}
		known := map[string]bool{}
		for _, model := range models {
			if model.Type != "" && model.Type != "text-generation" {
				continue
			}
			known[model.ID] = true
			choices = append(choices, setupModelChoice{
				Provider: provider.Kind, InstanceID: instID, ID: model.ID, RefID: model.ID,
				Name: model.ID, Group: provider.Name,
			})
		}
		for _, id := range savedIDsForProvider() {
			if !known[id] {
				choice := setupModelChoice{
					Provider: provider.Kind, InstanceID: instID, ID: id, RefID: id, Name: "Modèle actuel",
					Description: id + " (conservé depuis les réglages existants)", Group: provider.Name,
				}
				choices = append(choices, choice)
				unavailable[choice.Ref()] = true
			}
		}
	}
	if len(choices) == 0 {
		return nil, "", false, fmt.Errorf("aucun modèle n'est disponible sur les plateformes configurées")
	}

	selected := map[string]bool{}
	for _, choice := range choices {
		matches := false
		if defaultOpenAICompatConfigured && choice.providerPrefix() == defaultOpenAIProvider.InstanceID() {
			for _, raw := range current {
				id, ok := providerInstanceModelID(raw, defaultOpenAIProvider, providers)
				if !ok {
					continue
				}
				if id == choice.ID || providerInstanceModelRef(defaultOpenAIProvider, id) == choice.Ref() {
					matches = true
				}
			}
		} else {
			matches = containsString(current, choice.Ref())
		}
		if matches && !unavailable[choice.Ref()] {
			selected[choice.Ref()] = true
		}
	}
	if len(current) == 0 {
		// Fresh selection: the curated default OpenAI-compatible models when
		// connected, otherwise the preferred default or first available model.
		for _, choice := range choices {
			if defaultOpenAICompatConfigured && choice.providerPrefix() == defaultOpenAIProvider.InstanceID() && ((selectAllDefaultByDefault && choice.Curated) || choice.Default) && !unavailable[choice.Ref()] {
				selected[choice.Ref()] = true
			}
		}
	}
	for _, provider := range providers {
		if provider.Kind != codebox.ProviderLocal {
			continue
		}
		hasSavedLocal := false
		for _, raw := range current {
			if _, ok := providerInstanceModelID(raw, provider, providers); ok {
				hasSavedLocal = true
				break
			}
		}
		if hasSavedLocal {
			continue
		}
		// Local server models were explicitly installed on this machine; pre-select
		// them when no prior local selection exists for that instance so confirming
		// exposes them in OpenCode /models and Pi /model alongside any remote providers.
		instID := provider.InstanceID()
		for _, choice := range choices {
			if choice.providerPrefix() == instID && !unavailable[choice.Ref()] {
				selected[choice.Ref()] = true
			}
		}
	}
	defaultModel := currentDefault
	if defaultOpenAICompatConfigured {
		if _, ok := providerInstanceModelID(currentDefault, defaultOpenAIProvider, providers); ok {
			defaultModel = canonicalSetupModelRef(currentDefault)
		}
	}
	if defaultModel != "" && setupModelRefKnown(defaultModel, choices) && !unavailable[defaultModel] {
		selected[defaultModel] = true
	}
	if len(selected) == 0 {
		for _, choice := range choices {
			if !unavailable[choice.Ref()] {
				selected[choice.Ref()] = true
				break
			}
		}
	}
	if len(selected) == 0 {
		return nil, "", false, fmt.Errorf("aucun modèle sélectionné n'est disponible dans les catalogues")
	}
	// A default belonging to a managed platform that is no longer connected
	// must be replaced: keeping it would save an unusable model. Only a
	// genuinely unmanaged reference (e.g. a custom provider) is preserved.
	managedDefault := setupModelRefManagedForProviders(defaultModel, providers)
	externalDefault := defaultModel != "" && !setupModelRefKnown(defaultModel, choices) && !managedDefault
	if !selected[defaultModel] && !externalDefault {
		defaultModel = preferredSelectedChoiceRef(choices, selected)
	}
	initial := setupModelPicker{
		choices:         choices,
		selected:        selected,
		unavailable:     unavailable,
		defaultModel:    defaultModel,
		externalDefault: externalDefault,
		stepPrefix:      stepPrefix,
	}
	picked, err := setupModelPickerRun(initial)
	if err != nil {
		return nil, "", false, err
	}
	if !picked.done || picked.selectedCount() == 0 {
		return nil, "", false, fmt.Errorf("sélectionnez au moins un modèle disponible")
	}
	var modelIDs []string
	for _, choice := range choices {
		if picked.selected[choice.Ref()] && picked.isAvailable(choice.Ref()) {
			modelIDs = append(modelIDs, choice.Ref())
		}
	}
	return modelIDs, picked.defaultModel, true, nil
}

func setupModelRefKnown(ref string, choices []setupModelChoice) bool {
	for _, choice := range choices {
		if choice.Ref() == ref {
			return true
		}
	}
	return false
}

func preferredSelectedChoiceRef(choices []setupModelChoice, selected map[string]bool) string {
	for _, choice := range choices {
		if choice.Default && selected[choice.Ref()] {
			return choice.Ref()
		}
	}
	return firstSelectedChoiceRef(choices, selected)
}

func firstSelectedChoiceRef(choices []setupModelChoice, selected map[string]bool) string {
	for _, choice := range choices {
		if selected[choice.Ref()] {
			return choice.Ref()
		}
	}
	return ""
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// validateModelAgainstCatalogue checks the chosen model against the effective
// OpenAI-compatible provider's catalogue (validating the credential against
// that provider's host). It returns a warning string; catalogue unavailability
// is NOT a warning (the model is still written, and 'codebox models' re-checks
// later).
func validateModelAgainstCatalogue(model string) string {
	var resolved []codebox.InferenceProvider
	if settings, err := resolveProviderSettingsAt(resolveProjectRootForAux()); err == nil {
		if providers, rerr := resolveWizardProviders(nil, settings); rerr == nil {
			resolved = providers
		}
	}
	provider, _, ok := resolveCatalogueProviderForModel(resolved, model)
	if !ok {
		return ""
	}
	return validateModelAgainstProviderCatalogue(provider, model)
}

func validateModelAgainstProviderCatalogue(provider codebox.InferenceProvider, model string) string {
	return validateModelAgainstProviderCatalogueWithContext(context.Background(), provider, model)
}

func validateModelAgainstProviderCatalogueWithContext(ctx context.Context, provider codebox.InferenceProvider, model string) string {
	apiKey, err := resolveModelsProviderKey(ctx, provider)
	if err != nil {
		return "" // no key resolvable yet: nothing to validate against
	}
	var catalogue codebox.Catalogue
	if isDefaultOpenAICompatibleProvider(provider) {
		cache := codebox.CatalogueCache{
			FS:  codebox.DefaultFS,
			Dir: codebox.DefaultStateDir(),
			Fetch: func(ctx context.Context) (codebox.Catalogue, error) {
				return catalogueModelFetchFn(ctx, nil, apiKey, provider.CatalogueURL)
			},
		}
		catalogue, _, err = cache.Load(ctx)
	} else {
		catalogue, err = catalogueModelFetchFn(ctx, nil, apiKey, provider.CatalogueURL)
	}
	if err != nil {
		return "" // catalogue unreachable and no cache: not a validation failure
	}
	lookupID := strings.TrimPrefix(model, provider.InstanceID()+"/")
	if isDefaultOpenAICompatibleProvider(provider) {
		lookupID = canonicalOpenAICompatibleModelID(lookupID)
	}
	if _, ok := catalogue.Find(lookupID); !ok {
		return fmt.Sprintf("le modèle %q n'est pas dans le catalogue ; il a peut-être été retiré. 'codebox models' liste les identifiants valides.", model)
	}
	return ""
}

// errSetupCancelled marks a user cancellation, so abandonment statistics are
// only recorded for an explicit quit, never for a fatal error.
var errSetupCancelled = errors.New("setup annulé")

func cancelledSetupError(stateDir string) error {
	return fmt.Errorf("%w ; relancez 'codebox setup' pour reprendre là où il s'était arrêté (journal : %s)", errSetupCancelled, codebox.SetupJournalPath(stateDir))
}

// recordSetupAbandon queues the last stage reached when the user leaves the
// wizard. RecordStatsEvent resolves consent itself: a journal answer wins
// when present, and the durable decision applies otherwise (a user who
// already opted in does not lose their exits on a fresh run).
func recordSetupAbandon(stateDir, stage string) {
	codebox.RecordStatsEvent(codebox.DefaultFS, stateDir, codebox.StatsEventInput{
		Kind:    "abandon",
		Stage:   stage,
		Version: version,
	})
}

// setupStatsProviders lists the platforms actually connected at the end of
// setup, by kind. The final selection is what counts: a platform removed
// during "Modifier" must not be reported because its key was stored earlier.
// A user-supplied platform name is never recorded.
func setupStatsProviders(providers []codebox.InferenceProvider) []string {
	platforms := make([]string, 0, len(providers))
	for _, provider := range providers {
		platforms = append(platforms, string(provider.Kind))
	}
	return platforms
}

// credentialRetryPrompt offers the two answers to an unreachable endpoint. The
// key is NOT stored yet at this point: [R] re-enters it, [C] stores it
// unvalidated, and any other outcome (abort, end of input) stores nothing.
const credentialRetryPrompt = "[R] Réessayer  [C] Continuer sans vérifier"

// credentialRetryChoice asks whether to retry validation. It returns
// retry=true to re-enter the credential, abort=true to stop, and neither for
// a continue-without-verifying decision.
//
// A typo must not change the course of the run: an answer that is neither R
// nor C asks again. A missing answer (EOF) or an aborted form stops, because
// only an explicit choice may authorize storing an unvalidated credential.
func credentialRetryChoice(in *bufio.Reader, unreachableMessage string) (retry, abort bool) {
	if wizardHuhFn() {
		// huh only returns one of the two options (it re-asks on its own for
		// anything else), so an error here is an abort, never a "continue".
		choice := ""
		err := huhRun(huh.NewForm(
			huh.NewGroup(
				huh.NewSelect[string]().
					Title(unreachableMessage).
					Options(
						huh.NewOption("Réessayer", "retry"),
						huh.NewOption("Continuer sans vérifier", "continue"),
					).
					Value(&choice),
			),
		))
		switch {
		case err != nil:
			return false, true
		case choice == "retry":
			return true, false
		default:
			return false, false
		}
	}
	fmt.Println(credentialRetryPrompt)
	for {
		answer, ok := promptLine(in, "> ")
		if !ok {
			// End of input: nothing was chosen, so stop rather than store.
			return false, true
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "r", "réessayer", "reessayer":
			return true, false
		case "c", "continuer":
			return false, false
		}
		fmt.Printf("Réponse non reconnue. %s\n", credentialRetryPrompt)
	}
}

// githubTokenProbeFn validates a candidate GitHub token against the API. It
// is a package variable so tests can decide the probe outcome without the
// network, the same pattern as setupPreflightFn.
var githubTokenProbeFn = func(ctx context.Context, token string) codebox.CredentialProbe {
	return codebox.ValidateGitHubToken(ctx, nil, token)
}

// githubTokenURL is where a fine-grained token is created. Pinned by tests.
const githubTokenURL = "https://github.com/settings/personal-access-tokens/new"

// githubScreenText is the [3/3] screen: what GitHub is for, what to do
// without it, which token to create and with what rights. fallback selects
// the file-store wording, as on the provider key screen: the screen must not
// promise a keychain when --fallback is in use.
func githubScreenText(fallback bool) string {
	storeLine := "Le token est enregistré dans le trousseau de ce poste."
	if fallback {
		storeLine = "Le token est enregistré dans un fichier de ce poste, lisible par votre seul compte."
	}
	return fmt.Sprintf(`[3/3] GitHub (facultatif)

À quoi ça sert : l'agent travaille dans une sandbox. Pour récupérer son travail,
il peut push ses modifications sur GitHub et ouvrir une pull request en draft,
que vous relisez avant d'accepter les modifications.
Sans GitHub, vous récupérez les modifications avec : codebox workspace apply

Il faut un token GitHub « fine-grained » :
  1. Créez-le ici : %s
  2. Accès aux repos : uniquement les repos sur lesquels l'agent travaillera.
  3. Droits : Contents (lecture et écriture), Pull requests (lecture et écriture).
  4. Si le repo appartient à une organisation, elle peut devoir approuver le token.

%s Il n'est activé pour un projet
qu'après votre accord, lors de la configuration de ce projet.
`, githubTokenURL, storeLine)
}

// githubChoicePrompt is the line-renderer form of the screen's two options.
// Enter (empty answer) is the default: "Plus tard". The legacy y/n answers
// stay accepted: the previous screen asked a yes/no question and users (and
// scripts) answering out of habit must not be rejected.
const githubChoicePrompt = "[A] Ajouter un token maintenant  [P] Plus tard (codebox auth add github) [P] : "

// githubAddChoice reads the choice between adding a token now and deferring.
// An unreadable answer (EOF) is "Plus tard": the stage is optional, so the
// safe default never blocks the rest of setup.
func githubAddChoice(in *bufio.Reader) bool {
	for {
		answer, ok := promptLine(in, githubChoicePrompt)
		if !ok {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "", "p", "plus tard", "n", "non":
			return false
		case "a", "ajouter", "o", "oui", "y", "yes":
			return true
		}
		fmt.Printf("Réponse non reconnue. %s\n", githubChoicePrompt)
	}
}

const (
	// githubTokenPrompt is the input label; the typed value is never echoed.
	githubTokenPrompt = "Collez votre token (il ne s'affiche pas ; vide pour passer) : "
	// githubRefusedMessage explains a refused token; the wizard re-asks.
	githubRefusedMessage = "GitHub a refusé ce token. Vérifiez qu'il est complet, ou créez-en un nouveau."
	// githubUnreachableMessage distinguishes a network or proxy failure from
	// a refusal: the token may well be valid, so the user chooses.
	githubUnreachableMessage = "GitHub ne répond pas. Vérifiez votre connexion ou votre proxy."
	// githubClassicMessage warns about a broad-scope token and offers to
	// replace it. The [C]/[R] hint is part of the line-renderer message; the
	// huh renderer shows its own options with the warning as the title.
	githubClassicMessage = "Ce token est un token classique, avec des droits larges. Un token fine-grained, limité à vos repos, est recommandé. [C] Continuer  [R] Remplacer"
	// githubLaterMessage confirms the "Plus tard" outcome and the remedy.
	githubLaterMessage = "Plus tard : l'étape se rattrape avec : codebox auth add github"
)

// githubTokenStage runs the masked-token loop: validate, explain, re-ask on
// a refusal, warn on a broad-scope token. It returns stored=true once a
// token is in the store. Every exit that stores nothing (empty answer,
// aborted form, EOF) is the penalty-free "Plus tard" outcome.
func githubTokenStage(ctx context.Context, w codebox.SetupWizard, in *bufio.Reader) (bool, string, bool, error) {
	// Resolve and verify the store BEFORE prompting: a locked or
	// unavailable store must fail before the user types a secret (the same
	// contract the provider key stage keeps).
	if _, err := w.ResolveStore(ctx); err != nil {
		return false, "", false, err
	}
	for {
		var token string
		if wizardHuhFn() {
			value, err := huhSecret("Token GitHub", "L'entrée est masquée. Laissez vide pour passer cette étape.")
			if errors.Is(err, huh.ErrUserAborted) {
				return false, "", false, nil
			}
			if err != nil {
				return false, "", false, err
			}
			token = value
		} else {
			value, ok := promptSecret(in, githubTokenPrompt)
			if !ok {
				return false, "", false, nil
			}
			token = value
		}
		if token == "" {
			return false, "", false, nil
		}
		// Validate BEFORE writing: a token the user has not accepted (or
		// GitHub has not accepted) must not reach the store, or a later
		// setup would skip this screen and use it.
		probe, err := w.ValidateCredential(ctx, codebox.CredentialGithub, token)
		if err != nil {
			return false, "", false, err
		}
		if probe.Rejected {
			fmt.Println(githubRefusedMessage)
			fmt.Println()
			continue
		}
		if probe.Unreachable {
			fmt.Printf("%s (%s)\n", githubUnreachableMessage, probe.Detail)
			retry, abort := credentialRetryChoice(in, githubUnreachableMessage)
			if abort {
				return false, "", false, nil
			}
			if retry {
				fmt.Println()
				continue
			}
		}
		if probe.BroadScope {
			replace, abort := githubClassicChoice(in)
			if abort {
				return false, "", false, nil
			}
			if replace {
				fmt.Println()
				continue
			}
		}
		if err := w.PutCredential(ctx, codebox.CredentialGithub, token); err != nil {
			return false, "", false, err
		}
		switch {
		case probe.Unreachable:
			// "Continuer sans vérifier": stored, but unvalidated.
			fmt.Println("Token enregistré sans vérification.")
		case probe.Login != "":
			fmt.Printf("✅ Token valide : compte %s.\n", probe.Login)
		default:
			fmt.Println("✅ Token valide.")
		}
		return true, probe.Login, !probe.Unreachable, nil
	}
}

// githubClassicChoice asks what to do with a valid but broad-scope (classic)
// token: replace=true re-enters a token, abort=true leaves the stage, and
// neither accepts the token. The huh renderer shows the warning without the
// [C]/[R] hint, which belongs to the line renderer.
func githubClassicChoice(in *bufio.Reader) (replace, abort bool) {
	if wizardHuhFn() {
		choice := ""
		err := huhRun(huh.NewForm(
			huh.NewGroup(
				huh.NewSelect[string]().
					Title(githubClassicWarning).
					Options(
						huh.NewOption("Continuer", "continue"),
						huh.NewOption("Remplacer", "replace"),
					).
					Value(&choice),
			),
		))
		switch {
		case err != nil:
			return false, true
		case choice == "replace":
			return true, false
		default:
			return false, false
		}
	}
	fmt.Println(githubClassicMessage)
	for {
		answer, ok := promptLine(in, "> ")
		if !ok {
			return false, true
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "r", "remplacer":
			return true, false
		case "c", "continuer":
			return false, false
		}
		fmt.Printf("Réponse non reconnue. %s\n", githubClassicMessage)
	}
}

// githubClassicWarning is githubClassicMessage without the line-renderer's
// [C]/[R] hint, for the huh select title.
const githubClassicWarning = "Ce token est un token classique, avec des droits larges. Un token fine-grained, limité à vos repos, est recommandé."

func printPreflight(res codebox.SetupPreflight) {
	fmt.Printf("  Plateforme : %s\n", res.Platform)
	if !res.VirtualizationOK {
		fmt.Printf("  Virtualisation : %s\n", res.VirtualizationDetail)
	}
	if res.DiskDetail != "" {
		// A probe ran and failed: report the failure, never a fabricated 0.
		fmt.Printf("  Espace disque libre : échec du contrôle (%s)\n", res.DiskDetail)
	} else if !res.DiskOK && res.DiskFreeBytes >= 0 {
		fmt.Printf("  Espace disque libre : %s (au moins 1 Go requis)\n", humanBytes(res.DiskFreeBytes))
	}
}

// promptLine reads one line, reporting EOF as not-ok.
func promptLine(in *bufio.Reader, prompt string) (string, bool) {
	fmt.Print(prompt)
	line, err := in.ReadString('\n')
	if err != nil && line == "" {
		return "", false
	}
	return line, true
}

// stdinIsTTYFn is the TTY probe used by the wizard's promptSecret. It is a
// package variable so tests can force the non-TTY piped path regardless of
// what the test binary's stdin is (go test runs with stdin on a character
// device, which the probe would call a TTY).
var stdinIsTTYFn = isTTY

// promptSecret reads a secret with echo disabled where supported.
var passwordReaderFn = readPassword

func promptSecret(in *bufio.Reader, prompt string) (string, bool) {
	fmt.Print(prompt)
	if stdinIsTTYFn() {
		// Typed-ahead input: a line the user pasted before the prompt
		// appeared sits in the bufio buffer, and readPassword reads the
		// terminal directly — the buffered line would be lost or misread by
		// the NEXT prompt. Consume it first.
		if in.Buffered() > 0 {
			line, _ := promptLine(in, "")
			_ = line
		}
		value, err := passwordReaderFn()
		fmt.Println()
		if err != nil {
			return "", false
		}
		return strings.TrimSpace(value), true
	}
	// Non-TTY (piped answers): read a line and TRIM it. The raw line keeps
	// its newline, and a secret with a trailing newline both fails header
	// validation (net/http rejects it) and is stored corrupted.
	line, ok := promptLine(in, "")
	if !ok {
		return "", false
	}
	return strings.TrimSpace(line), true
}
