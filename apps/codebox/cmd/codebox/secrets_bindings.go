package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
)

// `codebox secrets bindings ...` and `codebox secrets profile ...` (Phase
// 2): the host-local approvals that decide which imported project secrets the
// Microsandbox proxy may expose, and to which destinations. Approving a
// destination is the security decision, so it is recorded on this host and
// never in the project.

type projectSecretBindingsOptions struct {
	Root      string
	Profile   string
	Component string
	Name      string
	GuestEnv  string
	Destin    []string
	// Delivery is "" for the default (proxy) or "--delivery guest" for a
	// value the guest reads locally.
	Delivery   string
	Clear      bool
	Fallback   bool
	ConfirmYes bool
}

func parseProjectSecretBindingsArgs(args []string) (projectSecretBindingsOptions, error) {
	opts := projectSecretBindingsOptions{Root: "."}
	seen := map[string]bool{}
	positional := []string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--root", "--profile", "--component", "--name", "--guest-env", "--destination", "--delivery":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return opts, errors.New(ui18n.Tf("secrets.error.flag_requires_value", map[string]any{"Flag": a}))
			}
			i++
			value := args[i]
			switch a {
			case "--root":
				opts.Root = value
			case "--profile":
				opts.Profile = value
			case "--component":
				opts.Component = value
			case "--name":
				opts.Name = value
			case "--guest-env":
				opts.GuestEnv = value
			case "--destination":
				opts.Destin = append(opts.Destin, value)
			case "--delivery":
				if value != codebox.ProjectSecretDeliveryProxy && value != codebox.ProjectSecretDeliveryGuest {
					return opts, errors.New(ui18n.Tf("secrets.bindings.error.invalid_delivery", map[string]any{
						"Proxy": codebox.ProjectSecretDeliveryProxy,
						"Guest": codebox.ProjectSecretDeliveryGuest,
					}))
				}
				opts.Delivery = value
			}
			seen[a] = true
		case "--clear", "--fallback", "--yes":
			if seen[a] {
				return opts, errors.New(ui18n.Tf("secrets.error.flag_once", map[string]any{"Flag": a}))
			}
			seen[a] = true
			switch a {
			case "--clear":
				opts.Clear = true
			case "--fallback":
				opts.Fallback = true
			case "--yes":
				opts.ConfirmYes = true
			}
		default:
			if strings.HasPrefix(a, "-") {
				return opts, errors.New(ui18n.Tf("secrets.bindings.error.unknown_flag", map[string]any{"Flag": a}))
			}
			positional = append(positional, a)
		}
	}
	// The component and variable may be given positionally, which reads better
	// for the common case: `bindings approve development ".env" API_KEY`.
	if len(positional) > 0 && opts.Profile == "" {
		opts.Profile = positional[0]
		positional = positional[1:]
	}
	if len(positional) > 0 && opts.Component == "" {
		opts.Component = positional[0]
		positional = positional[1:]
	}
	if len(positional) > 0 && opts.Name == "" {
		opts.Name = positional[0]
		positional = positional[1:]
	}
	if len(positional) > 0 {
		return opts, errors.New(ui18n.Tf("secrets.bindings.error.unexpected_arg", map[string]any{"Arg": positional[0]}))
	}
	return opts, nil
}

// projectSecretStoreForCLI resolves the store for the current project, using
// the same credential backend the import wrote to. The fallback store is
// selected only with the explicit --fallback flag, exactly like `auth` — but a
// store kind the project record already names wins over both, so `bindings
// list` reports what was actually imported instead of what a fresh probe would
// have chosen.
func projectSecretStoreForCLI(root string, fallback bool) (*codebox.ProjectSecretStore, error) {
	project, err := codebox.DiscoverProject(root)
	if err != nil {
		return nil, err
	}
	store, err := projectSecretsCredentialStoreFn(fallback)
	if err != nil {
		// The requested store could not be built — for instance --fallback on a
		// host with no usable config directory. Proceed only when the project
		// record names a store this host can actually resolve; otherwise the
		// original failure must survive, or the command would silently run
		// against a store the user did not ask for, and could mutate metadata
		// there.
		recorded, recErr := codebox.RecordedCredentialStore(project.Root, projectSecretsStateDirFn())
		if recErr != nil || recorded == nil {
			return nil, err
		}
		store = recorded
	} else if store, err = codebox.PreferRecordedCredentialStore(store, project.Root, projectSecretsStateDirFn()); err != nil {
		// The recorded kind wins. On a headless host the native adapter
		// resolves without error but never held the imported values, so
		// consulting the flag alone is exactly the mismatch this fixes.
		return nil, err
	}
	return projectSecretsStoreFactoryFn(project.Root, projectSecretsStateDirFn(), store)
}

func secretsProfileCmd(args []string) (int, error) {
	opts, err := parseProjectSecretBindingsArgs(args)
	if err != nil {
		return 2, err
	}
	if opts.Clear && opts.Profile != "" {
		return 2, errors.New(ui18n.T("secrets.profile.error.conflict"))
	}
	store, err := projectSecretStoreForCLI(opts.Root, opts.Fallback)
	if err != nil {
		return 1, err
	}
	if err := codebox.SetProjectSecretActiveProfile(codebox.DefaultFS, projectSecretsStateDirFn(), store.Namespace(), opts.Profile); err != nil {
		return 1, err
	}
	if opts.Clear {
		fmt.Println(ui18n.T("secrets.profile.cleared"))
		return 0, nil
	}
	fmt.Println(ui18n.Tf("secrets.profile.selected", map[string]any{
		"Root":    store.Root(),
		"Profile": opts.Profile,
	}))
	return 0, nil
}

func secretsBindingsCmd(args []string) (int, error) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, ui18n.T("secrets.bindings.usage"))
		return 2, nil
	}
	switch args[0] {
	case "list":
		return secretsBindingsListCmd(args[1:])
	case "approve":
		return secretsBindingsApproveCmd(args[1:])
	case "revoke":
		return secretsBindingsRevokeCmd(args[1:])
	default:
		return 2, errors.New(ui18n.Tf("secrets.bindings.error.unknown_subcommand", map[string]any{"Subcommand": args[0]}))
	}
}

func secretsBindingsListCmd(args []string) (int, error) {
	opts, err := parseProjectSecretBindingsArgs(args)
	if err != nil {
		return 2, err
	}
	store, err := projectSecretStoreForCLI(opts.Root, opts.Fallback)
	if err != nil {
		return 1, err
	}
	record, err := codebox.ReadProjectSecretBindingsRecordFor(store)
	if err != nil {
		return 1, err
	}
	profile := record.Profile
	if profile == "" {
		profile = ui18n.T("secrets.bindings.list.no_profile")
	}
	fmt.Println(ui18n.Tf("secrets.bindings.list.header", map[string]any{
		"Root":    store.Root(),
		"Profile": profile,
	}))
	if len(record.Bindings) == 0 {
		fmt.Println(ui18n.T("secrets.bindings.list.none"))
	} else {
		guestReadable := 0
		for _, b := range record.Bindings {
			if b.GuestReadable() {
				guestReadable++
				fmt.Println(ui18n.Tf("secrets.bindings.list.guest_entry", map[string]any{
					"Component": b.Component,
					"Name":      b.Name,
				}))
				continue
			}
			fmt.Println(ui18n.Tf("secrets.bindings.list.proxy_entry", map[string]any{
				"Component":    b.Component,
				"Name":         b.Name,
				"GuestEnv":     b.GuestEnv,
				"Destinations": strings.Join(b.Destinations, ", "),
			}))
		}
		if guestReadable > 0 {
			fmt.Println(ui18n.Tp("secrets.bindings.list.guest_summary", guestReadable, nil))
		}
	}
	if record.Pending != "" {
		fmt.Println(ui18n.Tf("secrets.bindings.list.undeliverable", map[string]any{"Reason": record.Pending}))
	}
	if len(record.Undelivered) > 0 {
		sort.Strings(record.Undelivered)
		fmt.Println(ui18n.Tf("secrets.bindings.list.undelivered", map[string]any{"Names": strings.Join(record.Undelivered, ", ")}))
	}
	fmt.Println(ui18n.T("secrets.bindings.list.footer"))
	return 0, nil
}

func secretsBindingsApproveCmd(args []string) (int, error) {
	opts, err := parseProjectSecretBindingsArgs(args)
	if err != nil {
		return 2, err
	}
	if opts.Profile == "" || opts.Component == "" || opts.Name == "" {
		return 2, errors.New(ui18n.T("secrets.bindings.approve.usage"))
	}
	guestReadable := opts.Delivery == codebox.ProjectSecretDeliveryGuest
	if !guestReadable && len(opts.Destin) == 0 {
		return 2, errors.New(ui18n.T("secrets.bindings.approve.error.destination_required"))
	}
	if guestReadable && len(opts.Destin) > 0 {
		return 2, errors.New(ui18n.T("secrets.bindings.approve.error.guest_forbids_destination"))
	}
	if guestReadable && opts.GuestEnv != "" {
		return 2, errors.New(ui18n.T("secrets.bindings.approve.error.guest_forbids_guest_env"))
	}
	// Confirmation was declared by --yes but never read, so the flag promised
	// a prompt that did not exist — including for --delivery guest, the action
	// that makes a real value readable inside the sandbox. The import path
	// already requires --yes for a non-interactive write; approval now follows
	// the same rule.
	//
	// The gate runs before the store is built and before any value is read: an
	// invocation that must be refused as invalid automation should not touch
	// the credential store, unlock a collection, or fail with an unrelated
	// lookup error instead of the --yes requirement.
	if !opts.ConfirmYes && !projectSecretsTTYFn() {
		return 2, errors.New(ui18n.T("secrets.bindings.approve.error.noninteractive_requires_yes"))
	}
	store, err := projectSecretStoreForCLI(opts.Root, opts.Fallback)
	if err != nil {
		return 1, err
	}
	stateDir := projectSecretsStateDirFn()
	binding := codebox.ProjectSecretBinding{
		Profile:      opts.Profile,
		Component:    opts.Component,
		Name:         opts.Name,
		Delivery:     opts.Delivery,
		GuestEnv:     opts.GuestEnv,
		Destinations: opts.Destin,
	}
	remoteProject := projectDeclaresSharedSecrets(opts.Root)
	if binding.GuestEnv == "" && !guestReadable {
		binding.GuestEnv = codebox.ProjectSecretGuestEnv(binding.Component, binding.Name)
	}
	// A remote project has no local imported value. Host-local approval only
	// records delivery metadata; the resolved gateway bundle is checked when a
	// guest-readable file is actually rendered at launch.
	if guestReadable && !remoteProject {
		// Fail here rather than at the next start: whether a value can be
		// written into a dotenv file exactly is a property of the value, and
		// the user is present now. A value that no encoding carries would
		// otherwise refuse every start until it is withdrawn.
		value, err := store.Get(context.Background(), binding.Profile, binding.Component, binding.Name)
		if err != nil {
			return 1, secretsWrappedError{
				msg: ui18n.Tf("secrets.bindings.approve.error.read_guest_value", map[string]any{
					"Name":      binding.Name,
					"Component": binding.Component,
					"Err":       err,
				}),
				err: err,
			}
		}
		if err := codebox.CheckGuestReadableValue(value); err != nil {
			return 1, secretsWrappedError{
				msg: ui18n.Tf("secrets.bindings.approve.error.undeliverable_guest_value", map[string]any{
					"Name":      binding.Name,
					"Component": binding.Component,
					"Err":       err,
				}),
				err: err,
			}
		}
	}
	if guestReadable {
		fmt.Println(ui18n.Tf("secrets.bindings.approve.notice_guest", map[string]any{
			"Component": binding.Component,
			"Name":      binding.Name,
			"Profile":   binding.Profile,
		}))
	} else {
		fmt.Println(ui18n.Tf("secrets.bindings.approve.notice_proxy", map[string]any{
			"Component":    binding.Component,
			"Name":         binding.Name,
			"Profile":      binding.Profile,
			"GuestEnv":     binding.GuestEnv,
			"Destinations": strings.Join(binding.Destinations, ", "),
		}))
	}
	// Validate before writing. Approving used to record the binding and switch
	// the active profile first, then check that it resolves — so a binding that
	// could not resolve (an unimported variable, a profile mismatch) left a
	// phantom approval and a changed active profile behind on the exit-1 path,
	// and `bindings list` then showed state the user never successfully
	// created. Nothing is written until the resolution question is answered.
	if !remoteProject {
		if err := store.ValidateBindingAgainst(binding, opts.Profile); err != nil {
			return 1, secretsWrappedError{
				msg: ui18n.Tf("secrets.bindings.approve.error.unresolvable", map[string]any{"Err": err}),
				err: err,
			}
		}
	} else if err := validateRemoteBindingAgainstManifest(opts.Root, binding); err != nil {
		return 1, secretsWrappedError{
			msg: ui18n.Tf("secrets.bindings.approve.error.remote_mismatch", map[string]any{"Err": err}),
			err: err,
		}
	}
	// An approval already in effect is reported as such: approvals are
	// upserted, so declining a re-run that only changes a destination or the
	// delivery mode leaves the previous approval active. Saying nothing was
	// recorded could read as "no sandbox access". A read failure is not fatal:
	// the prompt is a safety net, not a gate, and the approval itself still
	// validates — it only means this note cannot be shown.
	replacesExisting := false
	if record, rerr := codebox.ReadProjectSecretBindingsRecordFor(store); rerr == nil {
		for _, existing := range record.Bindings {
			if existing.Profile == binding.Profile && existing.Component == binding.Component && existing.Name == binding.Name {
				replacesExisting = true
				break
			}
		}
	}
	if !opts.ConfirmYes {
		description := ui18n.T("secrets.bindings.approve.confirm.description_proxy")
		if guestReadable {
			description = ui18n.T("secrets.bindings.approve.confirm.description_guest")
		}
		confirm, err := projectSecretsConfirmFn(ui18n.T("secrets.bindings.approve.confirm.title"), description, false)
		if err != nil {
			return 1, err
		}
		if !confirm {
			fmt.Println(ui18n.T("secrets.bindings.approve.cancelled"))
			if replacesExisting {
				fmt.Println(ui18n.T("secrets.bindings.approve.cancelled_existing_remains"))
			}
			return 0, nil
		}
	}
	// Record the approval first: it validates the binding, and a rejected
	// approval must not leave the project pointed at a different profile.
	if err := codebox.ApproveProjectSecretBinding(codebox.DefaultFS, stateDir, store.Namespace(), binding); err != nil {
		return 1, err
	}
	if err := codebox.SetProjectSecretActiveProfile(codebox.DefaultFS, stateDir, store.Namespace(), opts.Profile); err != nil {
		return 1, err
	}
	// Re-check what was actually persisted. The pre-write validation used an
	// in-memory candidate; this one reads the record back, so a failure here
	// means the write itself did not land as intended and must not be reported
	// as a working approval.
	if _, _, err := store.ApprovedDeliveries(); err != nil {
		return 1, secretsWrappedError{
			msg: ui18n.Tf("secrets.bindings.approve.error.recorded_unresolvable", map[string]any{"Err": err}),
			err: err,
		}
	}
	fmt.Println(ui18n.T("secrets.bindings.approve.done"))
	return 0, nil
}

func secretsBindingsRevokeCmd(args []string) (int, error) {
	opts, err := parseProjectSecretBindingsArgs(args)
	if err != nil {
		return 2, err
	}
	if opts.Profile == "" || opts.Component == "" || opts.Name == "" {
		return 2, errors.New(ui18n.T("secrets.bindings.revoke.usage"))
	}
	store, err := projectSecretStoreForCLI(opts.Root, opts.Fallback)
	if err != nil {
		return 1, err
	}
	stateDir := projectSecretsStateDirFn()
	// Read the binding before removing it: the consequence of a revocation is
	// not the same in the two modes, and the plaintext mode is the one where a
	// wrong message is dangerous.
	wasGuestReadable := false
	if record, err := codebox.ReadProjectSecretBindingsRecordFor(store); err == nil {
		for _, b := range record.Bindings {
			if b.Profile == opts.Profile && b.Component == opts.Component && b.Name == opts.Name {
				wasGuestReadable = b.GuestReadable()
			}
		}
	}
	removed, err := codebox.RevokeProjectSecretBinding(codebox.DefaultFS, stateDir, store.Namespace(), opts.Profile, opts.Component, opts.Name)
	if err != nil {
		return 1, err
	}
	if !removed {
		fmt.Println(ui18n.Tf("secrets.bindings.revoke.not_found", map[string]any{
			"Component": opts.Component,
			"Name":      opts.Name,
			"Profile":   opts.Profile,
		}))
		return 0, nil
	}
	fmt.Println(ui18n.Tf("secrets.bindings.revoke.done", map[string]any{
		"Component": opts.Component,
		"Name":      opts.Name,
	}))
	if wasGuestReadable {
		fmt.Println(ui18n.T("secrets.bindings.revoke.guest_note"))
	} else {
		fmt.Println(ui18n.T("secrets.bindings.revoke.proxy_note"))
	}
	return 0, nil
}
