package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

// authCmd implements `codebox auth <subcommand>` (P08): global credentials
// stored in a registered CredentialStorePlugin (macOS Keychain, Windows
// Credential Manager, Linux Secret Service, or the consented owner-only file
// store). The secret is never accepted through argv, never printed, and never
// written to a project file.
//
//	auth add [kind] [--stdin] [--credential-store <id>] [--fallback]
//	auth status
//	auth remove [kind] [--credential-store <id>] [--fallback]
//	auth use-fallback [kind]
func authCmd(args []string) (int, error) {
	return authCmdWithStore(args, "")
}

func authCmdWithStore(args []string, globalStore string) (int, error) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Usage : codebox auth add|status|remove [kind] [--stdin] [--credential-store <id>] [--fallback] | auth use-fallback [kind]")
		return 2, nil
	}
	switch args[0] {
	case "add":
		return authAddCmdWithStore(args[1:], globalStore)
	case "status":
		return authStatusCmd()
	case "remove":
		return authRemoveCmdWithStore(args[1:], globalStore)
	case "use-fallback":
		return authUseFallbackCmd(args[1:])
	default:
		return 2, fmt.Errorf("commande auth inconnue : %s (attendu : add, status, remove ou use-fallback)", args[0])
	}
}

// parseAuthArgs returns the credential kind, the --stdin flag and the
// --fallback flag. It delegates to parseAuthArgsWithStore so all credential
// kind validation goes through the compiled plugin registry.
func parseAuthArgs(args []string) (codebox.CredentialKind, bool, bool, error) {
	kind, stdin, fallback, _, err := parseAuthArgsWithStore(args, "")
	return kind, stdin, fallback, err
}

func parseAuthArgsWithStore(args []string, globalStore string) (codebox.CredentialKind, bool, bool, string, error) {
	reg, err := newPluginRegistry()
	if err != nil {
		return codebox.CredentialOpenAICompatible, false, false, "", err
	}
	kind := codebox.CredentialOpenAICompatible
	if defProv, derr := reg.DefaultProvider(); derr == nil && defProv.Capabilities().RequiresAPIKey {
		kind = codebox.CredentialKind(defProv.Meta().ID)
	}
	stdin, fallback := false, false
	storeID := strings.TrimSpace(globalStore)
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--stdin":
			stdin = true
		case a == "--fallback":
			fallback = true
		case a == "--credential-store" || strings.HasPrefix(a, "--credential-store="):
			val := ""
			if a == "--credential-store" {
				if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
					return kind, stdin, fallback, storeID, fmt.Errorf("--credential-store exige un identifiant de plugin")
				}
				i++
				val = args[i]
			} else {
				val = strings.TrimPrefix(a, "--credential-store=")
			}
			val = strings.TrimSpace(val)
			if val == "" {
				return kind, stdin, fallback, storeID, fmt.Errorf("--credential-store exige un identifiant de plugin")
			}
			if storeID != "" && storeID != val {
				return kind, stdin, fallback, storeID, fmt.Errorf("Sélectionnez exactement un trousseau d'identifiants.")
			}
			storeID = val
		default:
			if strings.HasPrefix(a, "-") {
				return kind, stdin, fallback, storeID, fmt.Errorf("type d'identifiant ou option inconnu : %s (attendu : %s, --stdin, --credential-store ou --fallback)", a, formatKnownAuthKinds(reg))
			}
			if !isKnownAuthCredentialKind(reg, a) {
				return kind, stdin, fallback, storeID, fmt.Errorf("type d'identifiant inconnu : %s (attendu : %s ou une référence <kind>:<host>)", a, formatKnownAuthKinds(reg))
			}
			kind = codebox.CredentialKind(a)
		}
	}
	if fallback && storeID != "" && storeID != "file" {
		return kind, stdin, fallback, storeID, fmt.Errorf("les options --fallback et --credential-store %s sont incompatibles", storeID)
	}
	if storeID != "" {
		if _, err := reg.CredentialStore(storeID); err != nil {
			return kind, stdin, fallback, storeID, err
		}
		if storeID == "file" {
			fallback = true
		}
	}
	return kind, stdin, fallback, storeID, nil
}

func isKnownAuthCredentialKind(reg *plugin.Registry, raw string) bool {
	if raw == string(codebox.CredentialGithub) || raw == string(codebox.CredentialContext7) {
		return true
	}
	if p, err := reg.Provider(raw); err == nil && p.Capabilities().RequiresAPIKey {
		return true
	}
	return core.IsProviderCredentialRef(reg, raw)
}

func formatKnownAuthKinds(reg *plugin.Registry) string {
	var names []string
	for _, p := range reg.Providers() {
		if p.Capabilities().RequiresAPIKey {
			names = append(names, p.Meta().ID)
		}
	}
	names = append(names, string(codebox.CredentialGithub), string(codebox.CredentialContext7))
	return strings.Join(names, ", ")
}

type pluginCredentialStoreAdapter struct {
	id    string
	inner plugin.CredentialStore
}

func (a pluginCredentialStoreAdapter) Kind() string {
	if a.inner != nil && strings.TrimSpace(a.inner.Kind()) != "" {
		return a.inner.Kind()
	}
	return a.id
}

func (a pluginCredentialStoreAdapter) Put(ctx context.Context, kind codebox.CredentialKind, value string) error {
	return a.inner.Put(ctx, plugin.CredentialKind(kind), value)
}

func (a pluginCredentialStoreAdapter) Get(ctx context.Context, kind codebox.CredentialKind) (string, error) {
	v, err := a.inner.Get(ctx, plugin.CredentialKind(kind))
	if errors.Is(err, plugin.ErrCredentialNotFound) {
		return "", codebox.ErrCredentialNotFound
	}
	return v, err
}

func (a pluginCredentialStoreAdapter) Remove(ctx context.Context, kind codebox.CredentialKind) error {
	err := a.inner.Remove(ctx, plugin.CredentialKind(kind))
	if errors.Is(err, plugin.ErrCredentialNotFound) {
		return codebox.ErrCredentialNotFound
	}
	return err
}

func (a pluginCredentialStoreAdapter) Verify(ctx context.Context) error {
	return a.inner.Verify(ctx)
}

func (a pluginCredentialStoreAdapter) Generation(ctx context.Context, kind codebox.CredentialKind) (string, error) {
	return a.inner.Generation(ctx, plugin.CredentialKind(kind))
}

// authStore resolves the store for an operation. Without --fallback it is
// the native store; with --fallback it is the consented file store. A nil
// native store (unsupported platform) is an explicit error, not a silent
// fallback.
func authStore(fallback bool) (codebox.CredentialStore, error) {
	store, _, err := authStoreFor("", fallback)
	return store, err
}

func configuredCredentialStoreConfig(storeID string) json.RawMessage {
	if us, ok := currentUserSettings(); ok && strings.TrimSpace(us.CredentialStore) == strings.TrimSpace(storeID) {
		return us.CredentialStoreConfig
	}
	return nil
}

func authStoreFor(storeID string, fallback bool) (codebox.CredentialStore, string, error) {
	reg, err := newPluginRegistry()
	if err != nil {
		return nil, "", err
	}
	explicit := strings.TrimSpace(storeID)
	if fallback {
		if explicit != "" && explicit != "file" {
			return nil, "", fmt.Errorf("les options --fallback et --credential-store %s sont incompatibles", explicit)
		}
		explicit = "file"
	}
	if explicit == "" {
		if envStore := strings.TrimSpace(os.Getenv(core.EnvCredentialStore)); envStore != "" {
			explicit = envStore
		} else if us, ok := currentUserSettings(); ok && strings.TrimSpace(us.CredentialStore) != "" {
			explicit = strings.TrimSpace(us.CredentialStore)
		}
	}
	if explicit != "" {
		p, err := reg.CredentialStore(explicit)
		if err != nil {
			return nil, "", err
		}
		storeCfg := configuredCredentialStoreConfig(explicit)
		if explicit == "file" {
			if _, oerr := p.Open(storeCfg); oerr != nil {
				return nil, "", oerr
			}
			customPath, perr := codebox.ParseFileCredentialStorePath(storeCfg)
			if perr != nil {
				return nil, "", perr
			}
			fsStore, ferr := codebox.ConsentFileStoreAt(customPath)
			return fsStore, "file", ferr
		}
		if p.Capabilities().Native {
			s := codebox.DefaultCredentialStore()
			if s == nil {
				return nil, "", fmt.Errorf("aucun trousseau natif sur cette plateforme ; indiquez --credential-store file ou --fallback pour utiliser le magasin de fichiers réservé au propriétaire après consentement")
			}
			return s, "native", nil
		}
		opened, oerr := p.Open(storeCfg)
		if oerr != nil {
			return nil, "", oerr
		}
		return pluginCredentialStoreAdapter{id: explicit, inner: opened}, explicit, nil
	}
	s := codebox.DefaultCredentialStore()
	if s == nil {
		return nil, "", fmt.Errorf("aucun trousseau natif sur cette plateforme ; indiquez --credential-store file ou --fallback pour utiliser le magasin de fichiers réservé au propriétaire après consentement")
	}
	return s, "native", nil
}

// readSecret obtains the secret without echoing it. Interactively it
// reads a masked line (the terminal is put in no-echo mode when
// supported); with --stdin it reads one line from standard input, the
// documented noninteractive path. argv is never a source.
func readSecret(stdin bool) (string, error) {
	if stdin || !isTTY() {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && err != io.EOF {
			return "", fmt.Errorf("lire le secret depuis l'entrée standard : %w", err)
		}
		return strings.TrimSpace(line), nil
	}
	// Interactive: no-echo when the terminal supports it. The no-echo
	// helper is best-effort; a terminal that cannot be configured still
	// reads a line, and the user is warned on the line above.
	if wizardHuhFn() {
		value, err := huhSecret("Secret", "Saisie masquée. Le secret est enregistré dans le trousseau natif du système.")
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(value), nil
	}
	fmt.Print("Saisissez le secret (saisie masquée lorsque le terminal le permet) : ")
	value, err := readPassword()
	fmt.Println()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(value), nil
}

func authAddCmd(args []string) (int, error) {
	return authAddCmdWithStore(args, "")
}

func authAddCmdWithStore(args []string, globalStore string) (int, error) {
	kind, useStdin, fallback, storeID, err := parseAuthArgsWithStore(args, globalStore)
	if err != nil {
		return 2, err
	}
	if !useStdin && isTTY() && !stdoutIsTTY() {
		return 1, fmt.Errorf("auth add interactif exige que la sortie standard soit un terminal ; elle est redirigée ou pointe vers %s", os.DevNull)
	}
	store, storeName, err := authStoreFor(storeID, fallback)
	if err != nil {
		return 1, err
	}
	// Probe the store first: an unavailable or locked store must fail
	// BEFORE the user types the secret. An absent file store is the one
	// expected first-run state when --fallback/--credential-store file
	// explicitly consents to create it on the first non-empty Put; Verify
	// itself remains side-effect-free.
	if err := store.Verify(context.Background()); err != nil &&
		!(storeName == "file" && errors.Is(err, codebox.ErrFileStoreAbsent)) {
		return 1, err
	}
	value, err := readSecret(useStdin)
	if err != nil {
		return 1, err
	}
	if value == "" {
		return 1, fmt.Errorf("secret vide ; rien n'a été enregistré")
	}
	if err := store.Put(context.Background(), kind, value); err != nil {
		return 1, err
	}
	// Bump the rotation marker after a successful write: a value change on a
	// running instance must schedule a refresh, not be swallowed by the
	// no-op path.
	codebox.BumpCredentialGeneration(kind)
	// Record which store received the value. A later read honours it, so the
	// user's explicit --fallback choice survives into every start even on a
	// host whose native adapter exists but cannot answer. The write also
	// repoints the record: storing natively after a fallback write must not
	// leave reads pinned to the older file value.
	if err := codebox.RecordCredentialStore(codebox.DefaultStateDir(), kind, store.Kind()); err != nil {
		// The value is stored but the choice is not, so the next start would
		// fall back to the native-first chain and — on a host without a D-Bus
		// session — fail to reach the credential just written. Reporting
		// success here would be exactly the false reassurance #201 is about.
		return 1, fmt.Errorf("identifiant %q enregistré dans le magasin %s, mais ce choix n'a pas pu être consigné (%w) ; le prochain démarrage pourrait chercher dans le magasin natif à la place", kind, store.Kind(), err)
	}
	fmt.Printf("Identifiant %q enregistré dans le magasin %s. Il est référencé par son nom (credentialRef), jamais écrit dans un fichier de projet.\n", kind, store.Kind())
	return 0, nil
}

// authUseFallbackCmd records that an already-stored credential lives in the
// consented file store, without asking for the value again.
//
// This exists for hosts that stored with `--fallback` before the store choice
// was recorded: the value is already on disk and correct, and asking the user to
// re-enter a secret they cannot read back would be the only alternative. It
// verifies the claim before recording it — a pin to a store that does not hold
// the kind would turn a working default chain into a hard not-found.
func authUseFallbackCmd(args []string) (int, error) {
	kind, _, _, err := parseAuthArgs(args)
	if err != nil {
		return 2, err
	}
	store, err := codebox.NewFileCredentialStore()
	if err != nil {
		return 1, err
	}
	if !store.HasCredential(kind) {
		return 1, fmt.Errorf("aucun identifiant %q dans le magasin de fichiers : enregistrez-en un d'abord avec 'codebox auth add %s --fallback'", kind, kind)
	}
	if err := codebox.RecordCredentialStore(codebox.DefaultStateDir(), kind, store.Kind()); err != nil {
		return 1, err
	}
	fmt.Printf("Enregistré que %q se trouve dans le magasin %s. Les prochains démarrages le liront là ; la valeur n'est ni lue ni modifiée par cette commande.\n", kind, store.Kind())
	return 0, nil
}

func authStatusCmd() (int, error) {
	ctx := context.Background()
	// Printed last, from every path: which store a start will read each kind
	// from is the recorded choice, not a probe. Saying so is what lets a
	// headless host trust that `start` uses the value it stored with
	// --fallback.
	defer func() {
		for _, kind := range codebox.KnownCredentialKinds() {
			recorded := codebox.RecordedCredentialStoreForKind(codebox.DefaultStateDir(), kind)
			if recorded == "" {
				continue
			}
			if store, definite := codebox.CredentialStoreForRead(codebox.DefaultStateDir(), kind); definite {
				fmt.Printf("%s : lu depuis le magasin %s\n", kind, store)
				continue
			}
			// A native record is where the value was last written, not a pin:
			// resolution still falls through to the file when the native entry
			// is gone, so promising the native store would contradict `start`.
			fmt.Printf("%s : dernière écriture dans le magasin %s (un démarrage se rabat sur le magasin de fichiers s'il y est absent)\n", kind, recorded)
		}
	}()
	native := codebox.DefaultCredentialStore()
	fmt.Printf("Trousseau natif : %s\n", codebox.StoreAvailability())
	if native != nil {
		if err := native.Verify(ctx); err != nil {
			var se *codebox.StoreError
			if errors.As(err, &se) {
				fmt.Printf("  état : %s (%s)\n", se.State, se.Err)
			} else {
				fmt.Printf("  état : erreur (%v)\n", err)
			}
		} else {
			// The probe is read-only by contract, so it cannot prove a write
			// will succeed: a keyring whose collection is locked answers a
			// lookup and then refuses to store. Saying so here is the
			// difference between "reachable" and "usable".
			fmt.Println("  état : joignable (sonde en lecture seule ; une collection verrouillée peut encore refuser les écritures)")
		}
		for _, kind := range codebox.KnownCredentialKinds() {
			if _, err := native.Get(ctx, kind); err == nil {
				fmt.Printf("  %s : enregistré\n", kind)
			} else if codebox.IsCredentialNotFound(err) {
				fmt.Printf("  %s : non enregistré\n", kind)
			} else {
				fmt.Printf("  %s : illisible (%v)\n", kind, err)
			}
		}
	}
	// The fallback store is reported but never created by a status read.
	fileStore, err := codebox.NewFileCredentialStore()
	if err == nil {
		if err := fileStore.Verify(ctx); err != nil {
			if errors.Is(err, codebox.ErrFileStoreAbsent) {
				fmt.Println("Magasin de fichiers de secours : absent (jamais créé ; 'auth add --fallback' y consent)")
				return 0, nil
			}
			var se *codebox.StoreError
			if errors.As(err, &se) {
				fmt.Printf("Magasin de fichiers de secours : %s (%s)\n", se.State, se.Err)
			} else {
				fmt.Printf("Magasin de fichiers de secours : erreur (%v)\n", err)
			}
			return 0, nil
		}
		var stored []string
		for _, kind := range codebox.KnownCredentialKinds() {
			if fileStore.HasCredential(kind) {
				stored = append(stored, string(kind))
			}
		}
		if len(stored) > 0 {
			fmt.Printf("Magasin de fichiers de secours : présent, contient : %s\n", strings.Join(stored, ", "))
		} else {
			fmt.Println("Magasin de fichiers de secours : présent, rien d'enregistré")
		}
	}
	return 0, nil
}

// resolveCredentialRefForAuth applies the same precedence as the run path
// (environment > effective OpenAI-compatible provider reference > legacy
// project > legacy user settings), from the discovered project root. Discovery
// or read failures mean "no reference", preserving auth's existing best-effort
// behavior.
func resolveCredentialRefForAuth() string {
	if v := strings.TrimSpace(os.Getenv("CODEBOX_CREDENTIAL_REF")); v != "" {
		return v
	}
	projectRoot := ""
	if pc, err := codebox.DiscoverProject("."); err == nil {
		projectRoot = pc.Root
	}
	var settings []codebox.ProviderSettings
	var err error
	if projectRoot != "" {
		settings, err = resolveProviderSettingsAt(projectRoot)
	} else {
		settings, err = resolveProviderSettings()
	}
	if err == nil {
		for _, provider := range settings {
			if provider.Kind == codebox.ProviderOpenAICompatible && strings.TrimSpace(provider.CredentialRef) != "" {
				return strings.TrimSpace(provider.CredentialRef)
			}
		}
	}
	if projectRoot != "" {
		if pm, readErr := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectRoot)); readErr == nil && strings.TrimSpace(pm.CredentialRef) != "" {
			return strings.TrimSpace(pm.CredentialRef)
		}
	}
	if path, err := codebox.UserSettingsPath(); err == nil {
		if us, readErr := codebox.ReadUserSettings(codebox.DefaultFS, path); readErr == nil {
			return strings.TrimSpace(us.CredentialRef)
		}
	}
	return ""
}

func authRemoveCmd(args []string) (int, error) {
	return authRemoveCmdWithStore(args, "")
}

func authRemoveCmdWithStore(args []string, globalStore string) (int, error) {
	kind, _, fallback, storeID, err := parseAuthArgsWithStore(args, globalStore)
	if err != nil {
		return 2, err
	}
	store, storeName, err := authStoreFor(storeID, fallback)
	if err != nil {
		return 1, err
	}
	// P09: revoke the access before deleting the credential. Microsandbox
	// instances bound through the proxy are revoked in place (live when
	// running, persisted when stopped); agent-vm instances hold the
	// plaintext credential, so removal while one runs is refused rather than
	// reported as a revocation it cannot be.
	// Revocation is scoped to the store being edited: the native and
	// fallback stores can both hold the kind, and removing one must not
	// revoke sandboxes bound to the other.
	// The project's credentialRef decides which store entry feeds the
	// OpenAI-compatible binding here. auth runs before project/config resolution
	// in main, so it is read explicitly: without it, removing a
	// differently-named entry that feeds OpenAI-compatible would look harmless
	// while an agent-vm guest still holds the readable credential.
	report, err := codebox.RevokeCredential(context.Background(), string(kind), storeName, resolveCredentialRefForAuth())
	if err != nil {
		return 1, err
	}
	for _, name := range report.LiveRevoked {
		fmt.Printf("Identifiant %q révoqué sur la sandbox en cours d'exécution %s.\n", kind, name)
	}
	for _, name := range report.StoppedCleared {
		fmt.Printf("Référence persistante de %q effacée de %s (effective à son prochain démarrage).\n", kind, name)
	}
	if len(report.Revolved) > 0 {
		fmt.Printf("Liaisons de la sandbox révoquées : %s.\n", strings.Join(report.Revolved, ", "))
	}
	if report.PlaceholderDangles {
		fmt.Fprintf(os.Stderr, "Attention : une sandbox en cours d'exécution conserve dans son environnement le marqueur %s désormais inerte jusqu'à son redémarrage ; les requêtes vers l'hôte auparavant autorisé échoueront, mais la chaîne du marqueur elle-même est divulguée. Redémarrez l'instance pour l'effacer.\n", kind)
	}
	if len(report.Pending) > 0 {
		fmt.Fprintf(os.Stderr, "Remarque : la source de %q n'a pas pu être confirmée pour %v ; leurs liaisons ont été révoquées plutôt que laissées en place. Redémarrez-les ou recréez-les pour supprimer toute référence orpheline.\n", kind, report.Pending)
	}
	if err := store.Remove(context.Background(), kind); err != nil {
		if codebox.IsCredentialNotFound(err) {
			fmt.Printf("Aucun identifiant %q enregistré dans le magasin %s.\n", kind, store.Kind())
			return 0, nil
		}
		return 1, err
	}
	// The entry is gone from this store. Drop the record only when it names this
	// store: the other store may still hold the kind, and its own record must
	// keep pointing at it.
	_ = codebox.ForgetCredentialStore(codebox.DefaultStateDir(), kind, store.Kind())
	fmt.Printf("Identifiant %q supprimé du magasin %s.\n", kind, store.Kind())
	return 0, nil
}
