package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
	"github.com/etalab-ia/codebox/packages/plugins"
)

// bindingsCmd implements `codebox bindings <subcommand>` (P09): the
// host-local per-project approval of optional credential bindings. An
// optional binding (github, context7) is inert until the project approves
// it; the record lives in host state, never in the repository.
//
//	bindings list
//	bindings approve <github|context7>
//	bindings revoke <github|context7>
func bindingsCmd(args []string, instance string) (int, error) {
	return bindingsCmdWithInvocation(InvocationContext{}, args, instance)
}

func bindingsCmdWithInvocation(inv InvocationContext, args []string, instance string) (int, error) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, ui18n.T("bindings.usage"))
		return 2, nil
	}
	stateDir := codebox.DefaultStateDir()
	path := codebox.BindingApprovalsPath(stateDir, instance)
	switch args[0] {
	case "list":
		return bindingsListCmd(path, instance)
	case "approve":
		return bindingsApproveCmd(path, args[1:])
	case "revoke":
		return bindingsRevokeCmdWithInvocation(inv, path, instance, args[1:])
	default:
		return 2, errors.New(ui18n.Tf("bindings.error.unknown_subcommand", map[string]any{"Subcommand": args[0]}))
	}
}

// bindingsListCmd shows every registered binding with its approval and
// storage state for this project. Values are never shown.
func bindingsListCmd(path, instance string) (int, error) {
	approvals, err := codebox.ReadBindingApprovals(codebox.DefaultFS, path)
	if err != nil {
		return 1, err
	}
	fmt.Println(ui18n.Tf("bindings.list.header", map[string]any{"Instance": instance}))
	for _, b := range codebox.RegisteredBindings() {
		if !b.Optional {
			fmt.Println(ui18n.Tf("bindings.list.always_bound", map[string]any{
				"Kind":       fmt.Sprintf("%-10s", b.Kind),
				"GuestEnv":   b.GuestEnv,
				"AllowHosts": strings.Join(b.AllowHosts, ", "),
			}))
			continue
		}
		state := ui18n.T("bindings.list.state.not_approved")
		if approvals.Approves(b.Kind) {
			state = ui18n.T("bindings.list.state.approved")
			if _, err := codebox.ReadStoredCredential(context.Background(), b.Kind); err != nil {
				state = ui18n.Tf("bindings.list.state.approved_no_credential", map[string]any{"Kind": string(b.Kind)})
			}
		}
		fmt.Println(ui18n.Tf("bindings.list.optional_entry", map[string]any{
			"Kind":       fmt.Sprintf("%-10s", b.Kind),
			"State":      fmt.Sprintf("%-12s", state),
			"GuestEnv":   b.GuestEnv,
			"AllowHosts": strings.Join(b.AllowHosts, ", "),
		}))
	}
	return 0, nil
}

// bindingsApproveCmd records the project's approval of an optional binding.
// The binding takes effect at the next start of the project's instance.
func bindingsApproveCmd(path string, args []string) (int, error) {
	if len(args) != 1 {
		return 2, errors.New(ui18n.T("bindings.approve.usage"))
	}
	kind, err := codebox.ParseOptionalBindingKind(args[0])
	if err != nil {
		return 2, err
	}
	if kind == codebox.CredentialGithub {
		project, err := codebox.DiscoverProject(".")
		if err != nil {
			return 1, secretsWrappedError{
				msg: ui18n.Tf("bindings.approve.github_requires_project", map[string]any{"Err": err}),
				err: err,
			}
		}
		if runtime, _ := projectRuntimeIsolation(project.Root); runtime != "" && runtime != codebox.RuntimeMicrosandbox {
			return 1, errors.New(ui18n.T("bindings.approve.github_microsandbox_only"))
		}
		if _, err := githubInitPreflightFn(project.Root); err != nil {
			return 1, err
		}
	}
	if err := codebox.ApproveBinding(codebox.DefaultFS, path, kind); err != nil {
		return 1, err
	}
	fmt.Println(ui18n.Tf("bindings.approve.success", map[string]any{"Kind": string(kind)}))
	return 0, nil
}

// revokeInstanceBindingWithInvocation delegates single-instance binding
// revocation to core.RevokeInstanceBinding across registered proxy runtimes.
func revokeInstanceBindingWithInvocation(ctx context.Context, inv InvocationContext, instance string, kind codebox.CredentialKind) (revoked bool, live bool, err error) {
	guestEnv, ok := codebox.BindingGuestEnv(kind)
	if !ok {
		return false, false, fmt.Errorf("unknown credential kind %q", kind)
	}
	inv, err = inv.EnsureRegistry()
	if err != nil {
		return false, false, err
	}
	return core.RevokeInstanceBinding(ctx, inv.Registry, instance, plugins.CredentialKind(kind), guestEnv)
}

// bindingsRevokeCmdWithInvocation lifts the approval and revokes the binding
// from the project's sandbox instance when one exists (live when running,
// persisted when stopped).
func bindingsRevokeCmdWithInvocation(inv InvocationContext, path, instance string, args []string) (int, error) {
	if len(args) != 1 {
		return 2, errors.New(ui18n.T("bindings.revoke.usage"))
	}
	// Parse the kind through the same validation as approve: an
	// unvalidated string would let `bindings revoke openai-compatible` strip
	// the mandatory provider proxy registration from a live sandbox.
	kind, err := codebox.ParseOptionalBindingKind(args[0])
	if err != nil {
		return 2, err
	}
	if err := codebox.RevokeBindingApproval(codebox.DefaultFS, path, kind); err != nil {
		return 1, err
	}
	revoked, live, err := revokeInstanceBindingWithInvocation(context.Background(), inv, instance, kind)
	if err != nil {
		return 1, err
	}
	switch {
	case revoked && live:
		fmt.Println(ui18n.Tf("bindings.revoke.live", map[string]any{
			"Kind":     string(kind),
			"Instance": instance,
		}))
	case revoked:
		fmt.Println(ui18n.Tf("bindings.revoke.stopped", map[string]any{
			"Kind":     string(kind),
			"Instance": instance,
		}))
	default:
		fmt.Println(ui18n.Tf("bindings.revoke.no_instance", map[string]any{"Kind": string(kind)}))
	}
	return 0, nil
}
