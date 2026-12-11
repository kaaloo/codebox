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
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
	"github.com/etalab-ia/codebox/packages/plugins"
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
	inv, err := newInvocation(nil, globalStore, false)
	if err != nil {
		return 2, err
	}
	return authCmdWithInvocation(inv, args)
}

func authCmdWithInvocation(inv InvocationContext, args []string) (int, error) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, ui18n.T("auth.usage"))
		return 2, nil
	}
	switch args[0] {
	case "add":
		return authAddCmdWithInvocation(inv, args[1:])
	case "status":
		return authStatusCmd()
	case "remove":
		return authRemoveCmdWithInvocation(inv, args[1:])
	case "use-fallback":
		return authUseFallbackCmd(args[1:])
	default:
		return 2, errors.New(ui18n.Tf("auth.error.unknown_subcommand", map[string]any{"Subcommand": args[0]}))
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
	inv, err := newInvocation(nil, globalStore, false)
	if err != nil {
		return codebox.CredentialOpenAICompatible, false, false, "", err
	}
	kind, stdin, updated, err := parseAuthArgsWithInvocation(inv, args)
	return kind, stdin, updated.Fallback, updated.ExplicitStore, err
}

func parseAuthArgsWithInvocation(inv InvocationContext, args []string) (codebox.CredentialKind, bool, InvocationContext, error) {
	var err error
	inv, err = inv.EnsureRegistry()
	if err != nil {
		return codebox.CredentialOpenAICompatible, false, inv, err
	}
	reg := inv.Registry
	kind := codebox.CredentialOpenAICompatible
	if defProv, derr := reg.DefaultProvider(); derr == nil && defProv.Capabilities().RequiresAPIKey {
		kind = codebox.CredentialKind(defProv.Meta().ID)
	}
	stdin := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--stdin":
			stdin = true
		case a == "--fallback":
			inv, err = inv.WithCredentialStore("", true)
			if err != nil {
				return kind, stdin, inv, err
			}
		case a == "--credential-store" || strings.HasPrefix(a, "--credential-store="):
			val := ""
			if a == "--credential-store" {
				if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
					return kind, stdin, inv, errors.New(ui18n.T("auth.error.credential_store_requires_id"))
				}
				i++
				val = args[i]
			} else {
				val = strings.TrimPrefix(a, "--credential-store=")
			}
			val = strings.TrimSpace(val)
			if val == "" {
				return kind, stdin, inv, errors.New(ui18n.T("auth.error.credential_store_requires_id"))
			}
			inv, err = inv.WithCredentialStore(val, false)
			if err != nil {
				return kind, stdin, inv, err
			}
		default:
			if strings.HasPrefix(a, "-") {
				return kind, stdin, inv, errors.New(ui18n.Tf("auth.error.unknown_kind_or_flag", map[string]any{
					"Arg":   a,
					"Known": formatKnownAuthKinds(reg),
				}))
			}
			if !isKnownAuthCredentialKind(reg, a) {
				return kind, stdin, inv, errors.New(ui18n.Tf("auth.error.unknown_kind", map[string]any{
					"Arg":   a,
					"Known": formatKnownAuthKinds(reg),
				}))
			}
			kind = codebox.CredentialKind(a)
		}
	}
	if inv.ExplicitStore != "" {
		if _, err := reg.CredentialStore(inv.ExplicitStore); err != nil {
			return kind, stdin, inv, err
		}
		if inv.ExplicitStore == "file" {
			inv.Fallback = true
		}
	}
	return kind, stdin, inv, nil
}

func isKnownAuthCredentialKind(reg *plugins.Registry, raw string) bool {
	if raw == string(codebox.CredentialGithub) || raw == string(codebox.CredentialContext7) {
		return true
	}
	if p, err := reg.Provider(raw); err == nil && p.Capabilities().RequiresAPIKey {
		return true
	}
	return core.IsProviderCredentialRef(reg, raw)
}

func formatKnownAuthKinds(reg *plugins.Registry) string {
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
	inner plugins.CredentialStore
}

func (a pluginCredentialStoreAdapter) Kind() string {
	if a.inner != nil && strings.TrimSpace(a.inner.Kind()) != "" {
		return a.inner.Kind()
	}
	return a.id
}

func (a pluginCredentialStoreAdapter) Put(ctx context.Context, kind codebox.CredentialKind, value string) error {
	return a.inner.Put(ctx, plugins.CredentialKind(kind), value)
}

func (a pluginCredentialStoreAdapter) Get(ctx context.Context, kind codebox.CredentialKind) (string, error) {
	v, err := a.inner.Get(ctx, plugins.CredentialKind(kind))
	if errors.Is(err, plugins.ErrCredentialNotFound) {
		return "", codebox.ErrCredentialNotFound
	}
	return v, err
}

func (a pluginCredentialStoreAdapter) Remove(ctx context.Context, kind codebox.CredentialKind) error {
	err := a.inner.Remove(ctx, plugins.CredentialKind(kind))
	if errors.Is(err, plugins.ErrCredentialNotFound) {
		return codebox.ErrCredentialNotFound
	}
	return err
}

func (a pluginCredentialStoreAdapter) Verify(ctx context.Context) error {
	return a.inner.Verify(ctx)
}

func (a pluginCredentialStoreAdapter) Generation(ctx context.Context, kind codebox.CredentialKind) (string, error) {
	return a.inner.Generation(ctx, plugins.CredentialKind(kind))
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
	inv, err := newInvocation(nil, storeID, fallback)
	if err != nil {
		return nil, "", err
	}
	return inv.OpenAuthStore()
}

// readSecret obtains the secret without echoing it. Interactively it
// reads a masked line (the terminal is put in no-echo mode when
// supported); with --stdin it reads one line from standard input, the
// documented noninteractive path. argv is never a source.
func readSecret(stdin bool) (string, error) {
	if stdin || !isTTY() {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && err != io.EOF {
			return "", fmt.Errorf("read secret from standard input: %w", err)
		}
		return strings.TrimSpace(line), nil
	}
	// Interactive: no-echo when the terminal supports it. The no-echo
	// helper is best-effort; a terminal that cannot be configured still
	// reads a line, and the user is warned on the line above.
	if wizardHuhFn() {
		value, err := huhSecret(ui18n.T("auth.prompt.secret_title"), ui18n.T("auth.prompt.secret_description"))
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(value), nil
	}
	fmt.Print(ui18n.T("auth.prompt.secret_line"))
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
	inv, err := newInvocation(nil, globalStore, false)
	if err != nil {
		return 2, err
	}
	return authAddCmdWithInvocation(inv, args)
}

func authAddCmdWithInvocation(inv InvocationContext, args []string) (int, error) {
	kind, useStdin, inv, err := parseAuthArgsWithInvocation(inv, args)
	if err != nil {
		return 2, err
	}
	if !useStdin && isTTY() && !stdoutIsTTY() {
		return 1, errors.New(ui18n.Tf("auth.add.stdout_not_tty", map[string]any{"DevNull": os.DevNull}))
	}
	store, storeName, err := inv.OpenAuthStore()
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
		return 1, errors.New(ui18n.T("auth.add.empty_secret"))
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
		return 1, secretsWrappedError{
			msg: ui18n.Tf("auth.add.record_store_failed", map[string]any{
				"Kind":  string(kind),
				"Store": store.Kind(),
				"Err":   err,
			}),
			err: err,
		}
	}
	fmt.Println(ui18n.Tf("auth.add.saved", map[string]any{
		"Kind":  string(kind),
		"Store": store.Kind(),
	}))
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
		return 1, errors.New(ui18n.Tf("auth.use_fallback.not_found", map[string]any{"Kind": string(kind)}))
	}
	if err := codebox.RecordCredentialStore(codebox.DefaultStateDir(), kind, store.Kind()); err != nil {
		return 1, err
	}
	fmt.Println(ui18n.Tf("auth.use_fallback.recorded", map[string]any{
		"Kind":  string(kind),
		"Store": store.Kind(),
	}))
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
				fmt.Println(ui18n.Tf("auth.status.read_from_store", map[string]any{
					"Kind":  string(kind),
					"Store": store,
				}))
				continue
			}
			// A native record is where the value was last written, not a pin:
			// resolution still falls through to the file when the native entry
			// is gone, so promising the native store would contradict `start`.
			fmt.Println(ui18n.Tf("auth.status.last_written_store", map[string]any{
				"Kind":  string(kind),
				"Store": recorded,
			}))
		}
	}()
	native := codebox.DefaultCredentialStore()
	fmt.Println(ui18n.Tf("auth.status.native_header", map[string]any{"Availability": codebox.StoreAvailability()}))
	if native != nil {
		if err := native.Verify(ctx); err != nil {
			var se *codebox.StoreError
			if errors.As(err, &se) {
				fmt.Println(ui18n.Tf("auth.status.native_state_error", map[string]any{
					"State": se.State,
					"Err":   se.Err,
				}))
			} else {
				fmt.Println(ui18n.Tf("auth.status.native_error", map[string]any{"Err": err}))
			}
		} else {
			// The probe is read-only by contract, so it cannot prove a write
			// will succeed: a keyring whose collection is locked answers a
			// lookup and then refuses to store. Saying so here is the
			// difference between "reachable" and "usable".
			fmt.Println(ui18n.T("auth.status.native_reachable"))
		}
		for _, kind := range codebox.KnownCredentialKinds() {
			if _, err := native.Get(ctx, kind); err == nil {
				fmt.Println(ui18n.Tf("auth.status.kind_stored", map[string]any{"Kind": string(kind)}))
			} else if codebox.IsCredentialNotFound(err) {
				fmt.Println(ui18n.Tf("auth.status.kind_not_stored", map[string]any{"Kind": string(kind)}))
			} else {
				fmt.Println(ui18n.Tf("auth.status.kind_unreadable", map[string]any{
					"Kind": string(kind),
					"Err":  err,
				}))
			}
		}
	}
	// The fallback store is reported but never created by a status read.
	fileStore, err := codebox.NewFileCredentialStore()
	if err == nil {
		if err := fileStore.Verify(ctx); err != nil {
			if errors.Is(err, codebox.ErrFileStoreAbsent) {
				fmt.Println(ui18n.T("auth.status.fallback_absent"))
				return 0, nil
			}
			var se *codebox.StoreError
			if errors.As(err, &se) {
				fmt.Println(ui18n.Tf("auth.status.fallback_state_error", map[string]any{
					"State": se.State,
					"Err":   se.Err,
				}))
			} else {
				fmt.Println(ui18n.Tf("auth.status.fallback_error", map[string]any{"Err": err}))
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
			fmt.Println(ui18n.Tf("auth.status.fallback_contains", map[string]any{"Kinds": strings.Join(stored, ", ")}))
		} else {
			fmt.Println(ui18n.T("auth.status.fallback_empty"))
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
	inv, err := newInvocation(nil, globalStore, false)
	if err != nil {
		return 2, err
	}
	return authRemoveCmdWithInvocation(inv, args)
}

// authRevokeCredentialFn invokes runtime credential revocation before removing
// a credential from the host store. It defaults to plugin-driven core.Revoker
// over inv.Registry, and stays injectable so CLI tests do not touch the real
// host Microsandbox SDK or extract its FFI library into t.TempDir().
var authRevokeCredentialFn = revokeCredentialViaCore

func revokeCredentialViaCore(ctx context.Context, inv InvocationContext, kind, storeName, activeRef string) (core.RevokeReport, error) {
	inv, err := inv.EnsureRegistry()
	if err != nil {
		return core.RevokeReport{}, err
	}
	revoker := core.Revoker{
		Registry:            inv.Registry,
		StateDir:            codebox.DefaultStateDir(),
		ActiveCredentialRef: activeRef,
	}
	return revoker.Revoke(ctx, plugins.RevokeRequest{
		Entry: kind,
		Kind:  plugins.CredentialKind(kind),
		Store: storeName,
	})
}

func authRemoveCmdWithInvocation(inv InvocationContext, args []string) (int, error) {
	kind, _, inv, err := parseAuthArgsWithInvocation(inv, args)
	if err != nil {
		return 2, err
	}
	store, storeName, err := inv.OpenAuthStore()
	if err != nil {
		return 1, err
	}
	// P09: revoke the access before deleting the credential. Proxy-transport
	// runtimes (such as microsandbox) revoke in place (live when running,
	// persisted when stopped); plaintext-transport runtimes (such as agent-vm)
	// refuse removal while running before any proxy runtime is mutated.
	// Revocation is scoped to the store being edited: the native and
	// fallback stores can both hold the kind, and removing one must not
	// revoke sandboxes bound to the other.
	// The project's credentialRef decides which store entry feeds the
	// OpenAI-compatible binding here. auth runs before project/config resolution
	// in main, so it is read explicitly: without it, removing a
	// differently-named entry that feeds OpenAI-compatible would look harmless
	// while a plaintext guest still holds the readable credential.
	report, err := authRevokeCredentialFn(context.Background(), inv, string(kind), storeName, resolveCredentialRefForAuth())
	if err != nil {
		return 1, err
	}
	for _, name := range report.LiveRevoked {
		fmt.Println(ui18n.Tf("auth.remove.live_revoked", map[string]any{
			"Kind": string(kind),
			"Name": name,
		}))
	}
	for _, name := range report.StoppedCleared {
		fmt.Println(ui18n.Tf("auth.remove.stopped_cleared", map[string]any{
			"Kind": string(kind),
			"Name": name,
		}))
	}
	if len(report.RevokedEnvs) > 0 {
		fmt.Println(ui18n.Tf("auth.remove.revoked_envs", map[string]any{"Envs": strings.Join(report.RevokedEnvs, ", ")}))
	}
	if report.PlaceholderDangles {
		fmt.Fprintln(os.Stderr, ui18n.Tf("auth.remove.placeholder_dangles", map[string]any{"Kind": string(kind)}))
	}
	if len(report.Pending) > 0 {
		fmt.Fprintln(os.Stderr, ui18n.Tf("auth.remove.pending", map[string]any{
			"Kind":      string(kind),
			"Instances": report.Pending,
		}))
	}
	if err := store.Remove(context.Background(), kind); err != nil {
		if codebox.IsCredentialNotFound(err) {
			fmt.Println(ui18n.Tf("auth.remove.not_found", map[string]any{
				"Kind":  string(kind),
				"Store": store.Kind(),
			}))
			return 0, nil
		}
		return 1, err
	}
	// The entry is gone from this store. Drop the record only when it names this
	// store: the other store may still hold the kind, and its own record must
	// keep pointing at it.
	_ = codebox.ForgetCredentialStore(codebox.DefaultStateDir(), kind, store.Kind())
	fmt.Println(ui18n.Tf("auth.remove.removed", map[string]any{
		"Kind":  string(kind),
		"Store": store.Kind(),
	}))
	return 0, nil
}
