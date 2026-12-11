// Package secretservice implements the Linux Secret Service host
// CredentialStorePlugin (gnome-keyring / KWallet via `secret-tool`).
//
// Secret values never travel in process argv: `secret-tool store` reads the
// value on stdin and `secret-tool lookup` prints it on stdout. The package
// compiles on every OS so its unit tests run cross-platform; platform filtering
// is declared via PluginMeta.Platforms and enforced at compile time in
// cmd/codebox.
package secretservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/packages/plugins/storeutil"
)

// PluginID is the stable machine identifier for the Linux Secret Service store.
const PluginID = "secret-service"

var (
	_ plugins.CredentialStorePlugin = (*Plugin)(nil)
	_ plugins.CredentialStore       = (*Store)(nil)
)

// Plugin registers the Linux Secret Service credential store.
type Plugin struct {
	// Runner overrides command execution in tests; nil uses OSCommandRunner.
	Runner storeutil.CommandRunner
}

// New returns a new Linux Secret Service CredentialStorePlugin.
func New() *Plugin { return &Plugin{} }

func (p *Plugin) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{
		ID:          PluginID,
		DisplayName: "Secret Service Linux (libsecret)",
		Description: "Stockage chiffré natif via D-Bus Secret Service (gnome-keyring ou KWallet) avec `secret-tool`.",
		Platforms:   []string{"linux"},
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
		return nil, fmt.Errorf("configuration du trousseau Secret Service invalide : %w", err)
	}
	return &Store{Runner: p.Runner}, nil
}

// Store persists host credentials in the Linux Secret Service via `secret-tool`.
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

func isLockedStderr(stderr string) bool {
	lower := strings.ToLower(stderr)
	return strings.Contains(lower, "collection") &&
		(strings.Contains(lower, "locked") || strings.Contains(lower, "unlock"))
}

func execError(op string, res storeutil.ExecResult, err error) *plugins.StoreError {
	if errors.Is(err, exec.ErrNotFound) {
		return &plugins.StoreError{
			Op:    op,
			Kind:  PluginID,
			State: plugins.StoreStateUnavailable,
			Err:   fmt.Errorf("%w (installez le paquet libsecret-tools sous Debian/Ubuntu ou libsecret sous Fedora/Arch, ou utilisez --fallback)", err),
		}
	}
	return storeutil.ClassifyExecError(op, PluginID, res, err)
}

func (s *Store) Put(ctx context.Context, kind plugins.CredentialKind, value string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	service, err := storeutil.ServiceName(kind)
	if err != nil {
		return err
	}
	if err := storeutil.ValidateSingleLineSecret(value); err != nil {
		return err
	}
	res, err := s.runner().RunStdin(ctx, strings.NewReader(value), "secret-tool", "store",
		"--label", service, "service", service)
	if err != nil {
		return execError("add", res, err)
	}
	if res.ExitCode != 0 {
		if isLockedStderr(res.Stderr) {
			return storeutil.StoreErrorf("add", s.Kind(), plugins.StoreStateLocked, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		return storeutil.StoreErrorf("add", s.Kind(), plugins.StoreStateDenied, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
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
	res, err := s.runner().Run(ctx, "secret-tool", "lookup", "service", service)
	if err != nil {
		return "", execError("get", res, err)
	}
	if res.ExitCode != 0 {
		if strings.TrimSpace(res.Stderr) == "" {
			return "", plugins.ErrCredentialNotFound
		}
		if isLockedStderr(res.Stderr) {
			return "", storeutil.StoreErrorf("get", s.Kind(), plugins.StoreStateLocked, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		return "", storeutil.StoreErrorf("get", s.Kind(), plugins.StoreStateDenied, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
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
	res, err := s.runner().Run(ctx, "secret-tool", "clear", "service", service)
	if err != nil {
		return execError("remove", res, err)
	}
	if res.ExitCode != 0 {
		if strings.TrimSpace(res.Stderr) == "" {
			return plugins.ErrCredentialNotFound
		}
		if isLockedStderr(res.Stderr) {
			return storeutil.StoreErrorf("remove", s.Kind(), plugins.StoreStateLocked, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		return storeutil.StoreErrorf("remove", s.Kind(), plugins.StoreStateDenied, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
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
	res, err := s.runner().Run(ctx, "secret-tool", "lookup", "service", service)
	if err != nil {
		return execError("verify", res, err)
	}
	if res.ExitCode != 0 {
		if strings.TrimSpace(res.Stderr) == "" {
			return nil
		}
		if isLockedStderr(res.Stderr) {
			return storeutil.StoreErrorf("verify", s.Kind(), plugins.StoreStateLocked, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		return storeutil.StoreErrorf("verify", s.Kind(), plugins.StoreStateDenied, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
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
