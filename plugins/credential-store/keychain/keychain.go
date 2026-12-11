// Package keychain implements the macOS Keychain host CredentialStorePlugin
// backed by the native `security` CLI.
//
// Secret values never travel in process argv: writes send their interactive
// subcommand line on `security -i` stdin, and reads receive the secret on
// stdout. The package compiles on every OS so its unit tests run cross-platform;
// platform filtering is declared via PluginMeta.Platforms and enforced at
// compile time in cmd/codebox.
package keychain

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/packages/plugins/storeutil"
)

// PluginID is the stable machine identifier for the macOS Keychain store.
const PluginID = "keychain"

var (
	_ plugins.CredentialStorePlugin = (*Plugin)(nil)
	_ plugins.CredentialStore       = (*Store)(nil)
)

// Plugin registers the macOS Keychain credential store.
type Plugin struct {
	// Runner overrides command execution in tests; nil uses OSCommandRunner.
	Runner storeutil.CommandRunner
}

// New returns a new macOS Keychain CredentialStorePlugin.
func New() *Plugin { return &Plugin{} }

func (p *Plugin) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{
		ID:          PluginID,
		DisplayName: "Trousseau macOS (Keychain)",
		Description: "Stockage chiffré natif dans le trousseau d'accès macOS via la commande `security`.",
		Platforms:   []string{"darwin"},
	}
}

func (p *Plugin) Capabilities() plugins.CredentialStoreCapabilities {
	return plugins.CredentialStoreCapabilities{
		Native:          true,
		RequiresConsent: false,
	}
}

func (p *Plugin) Priority() int {
	return plugins.StorePriorityNative
}

func (p *Plugin) ConfigFields() []plugins.FieldSpec { return nil }

func (p *Plugin) Open(rawCfg json.RawMessage) (plugins.CredentialStore, error) {
	var empty struct{}
	if err := storeutil.DecodeStrictJSON(rawCfg, &empty); err != nil {
		return nil, fmt.Errorf("configuration du trousseau Keychain invalide : %w", err)
	}
	return &Store{Runner: p.Runner}, nil
}

// Store persists host credentials in macOS Keychain via `security`.
type Store struct {
	Runner storeutil.CommandRunner
}

func (s *Store) runner() storeutil.CommandRunner {
	if s.Runner != nil {
		return s.Runner
	}
	return storeutil.OSCommandRunner{}
}

func (s *Store) Kind() string { return PluginID }

func keychainFailureState(stderr string) string {
	lower := strings.ToLower(stderr)
	if strings.Contains(lower, "interaction is not allowed") || strings.Contains(lower, "is locked") {
		return plugins.StoreStateLocked
	}
	return plugins.StoreStateDenied
}

func (s *Store) Put(ctx context.Context, kind plugins.CredentialKind, value string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	service, err := storeutil.ServiceName(kind)
	if err != nil {
		return err
	}
	if err := storeutil.ValidateKeychainSecret(value); err != nil {
		return err
	}
	line := fmt.Sprintf("add-generic-password -U -s %s -a codebox -w %s\n", service, value)
	res, err := s.runner().RunStdin(ctx, strings.NewReader(line), "security", "-i")
	if err != nil {
		return storeutil.ClassifyExecError("add", s.Kind(), res, err)
	}
	if res.ExitCode != 0 {
		return storeutil.StoreErrorf("add", s.Kind(), keychainFailureState(res.Stderr), "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

func (s *Store) Get(ctx context.Context, kind plugins.CredentialKind) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	service, err := storeutil.ServiceName(kind)
	if err != nil {
		return "", err
	}
	res, err := s.runner().Run(ctx, "security", "find-generic-password", "-s", service, "-w")
	if err != nil {
		return "", storeutil.ClassifyExecError("get", s.Kind(), res, err)
	}
	if res.ExitCode != 0 {
		if strings.Contains(res.Stderr, "could not be found") {
			return "", plugins.ErrCredentialNotFound
		}
		return "", storeutil.StoreErrorf("get", s.Kind(), keychainFailureState(res.Stderr), "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	value := strings.TrimSuffix(res.Stdout, "\n")
	if value == "" {
		return "", storeutil.StoreErrorf("get", s.Kind(), plugins.StoreStateCorrupt, "valeur vide enregistrée pour %s", kind)
	}
	return value, nil
}

func (s *Store) Remove(ctx context.Context, kind plugins.CredentialKind) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	service, err := storeutil.ServiceName(kind)
	if err != nil {
		return err
	}
	line := fmt.Sprintf("delete-generic-password -s %s\n", service)
	res, err := s.runner().RunStdin(ctx, strings.NewReader(line), "security", "-i")
	if err != nil {
		return storeutil.ClassifyExecError("remove", s.Kind(), res, err)
	}
	if res.ExitCode != 0 {
		if strings.Contains(res.Stderr, "could not be found") {
			return plugins.ErrCredentialNotFound
		}
		return storeutil.StoreErrorf("remove", s.Kind(), keychainFailureState(res.Stderr), "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

func (s *Store) Verify(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	service, err := storeutil.ServiceName("__verify__")
	if err != nil {
		return err
	}
	res, err := s.runner().Run(ctx, "security", "find-generic-password", "-s", service, "-w")
	if err != nil {
		return storeutil.ClassifyExecError("verify", s.Kind(), res, err)
	}
	if res.ExitCode != 0 {
		if strings.Contains(res.Stderr, "could not be found") {
			return nil
		}
		return storeutil.StoreErrorf("verify", s.Kind(), keychainFailureState(res.Stderr), "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return storeutil.StoreErrorf("verify", s.Kind(), plugins.StoreStateCorrupt, "sentinelle de vérification trouvée de façon inattendue dans le Keychain")
}

func (s *Store) Generation(ctx context.Context, kind plugins.CredentialKind) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := plugins.ValidateCredentialKind(kind); err != nil {
		return "", err
	}
	return "", nil
}
