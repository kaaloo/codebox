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

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/secrets/internal/storeutil"
)

// PluginID is the stable machine identifier for the Linux Secret Service store.
const PluginID = "secret-service"

var (
	_ plugin.CredentialStorePlugin = (*Plugin)(nil)
	_ plugin.CredentialStore       = (*Store)(nil)
)

// Plugin registers the Linux Secret Service credential store.
type Plugin struct {
	// Runner overrides command execution in tests; nil uses OSCommandRunner.
	Runner storeutil.CommandRunner
}

// New returns a new Linux Secret Service CredentialStorePlugin.
func New() *Plugin { return &Plugin{} }

func (p *Plugin) Meta() plugin.PluginMeta {
	return plugin.PluginMeta{
		ID:          PluginID,
		DisplayName: "Secret Service Linux (libsecret)",
		Description: "Stockage chiffré natif via D-Bus Secret Service (gnome-keyring ou KWallet) avec `secret-tool`.",
		Platforms:   []string{"linux"},
	}
}

func (p *Plugin) Capabilities() plugin.CredentialStoreCapabilities {
	return plugin.CredentialStoreCapabilities{
		Native:          true,
		RequiresConsent: false,
	}
}

func (p *Plugin) Priority() int {
	return plugin.StorePriorityNative
}

func (p *Plugin) ConfigFields() []plugin.FieldSpec { return nil }

func (p *Plugin) Open(rawCfg json.RawMessage) (plugin.CredentialStore, error) {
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

func execError(op string, res storeutil.ExecResult, err error) *plugin.StoreError {
	if errors.Is(err, exec.ErrNotFound) {
		return &plugin.StoreError{
			Op:    op,
			Kind:  PluginID,
			State: plugin.StoreStateUnavailable,
			Err:   fmt.Errorf("%w (installez le paquet libsecret-tools sous Debian/Ubuntu ou libsecret sous Fedora/Arch, ou utilisez --fallback)", err),
		}
	}
	return storeutil.ClassifyExecError(op, PluginID, res, err)
}

func (s *Store) Put(ctx context.Context, kind plugin.CredentialKind, value string) error {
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
			return storeutil.StoreErrorf("add", s.Kind(), plugin.StoreStateLocked, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		return storeutil.StoreErrorf("add", s.Kind(), plugin.StoreStateDenied, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

func (s *Store) Get(ctx context.Context, kind plugin.CredentialKind) (string, error) {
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
			return "", plugin.ErrCredentialNotFound
		}
		if isLockedStderr(res.Stderr) {
			return "", storeutil.StoreErrorf("get", s.Kind(), plugin.StoreStateLocked, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		return "", storeutil.StoreErrorf("get", s.Kind(), plugin.StoreStateDenied, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	value := strings.TrimSuffix(res.Stdout, "\n")
	if value == "" {
		return "", storeutil.StoreErrorf("get", s.Kind(), plugin.StoreStateCorrupt, "valeur vide enregistrée pour %s", kind)
	}
	return value, nil
}

func (s *Store) Remove(ctx context.Context, kind plugin.CredentialKind) error {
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
			return plugin.ErrCredentialNotFound
		}
		if isLockedStderr(res.Stderr) {
			return storeutil.StoreErrorf("remove", s.Kind(), plugin.StoreStateLocked, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		return storeutil.StoreErrorf("remove", s.Kind(), plugin.StoreStateDenied, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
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
			return storeutil.StoreErrorf("verify", s.Kind(), plugin.StoreStateLocked, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		return storeutil.StoreErrorf("verify", s.Kind(), plugin.StoreStateDenied, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

func (s *Store) Generation(ctx context.Context, kind plugin.CredentialKind) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := plugin.ValidateCredentialKind(kind); err != nil {
		return "", err
	}
	return "", nil
}
