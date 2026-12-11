package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
)

// workspaceCmd implements `codebox workspace <subcommand>` (P22): the
// sealed guest workspace. The host checkout is never mounted into the guest,
// so this is the only place content crosses the boundary.
//
//	workspace status          # what would cross, what the filter refuses, and why
//	workspace sync [--force]  # refresh the guest workspace from the host checkout
//	workspace allow <path>    # record a per-file re-inclusion past the filter
//	workspace deny <path>     # drop a recorded re-inclusion
//	workspace export [--out <file>]  # write the guest's diff to the host for review
//	workspace apply [--all]   # apply the agent's changes to the host checkout
//	workspace recover          # boot a stopped upgraded sandbox to deliver its guest changes
//
// The transfer source of status, allow and apply is the configured workspace
// dir (WORKSPACE_DIR, or the discovered project root) — the same source
// provisioning copies from, so the two sides of the boundary agree.
func workspaceCmd(args []string, cfg codebox.Config, instance string) (int, error) {
	return workspaceCmdWithInvocation(InvocationContext{}, args, cfg, "", instance, cfg.WorkspaceDir, codebox.ManagedOverlay{})
}

func workspaceCmdWithInvocation(
	inv InvocationContext,
	args []string,
	cfg codebox.Config,
	requestedRuntime string,
	instance string,
	projectRoot string,
	overlay codebox.ManagedOverlay,
) (int, error) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, ui18n.T("workspace.usage"))
		return 2, nil
	}
	stateDir := codebox.DefaultStateDir()
	store := codebox.TransferOptInStore{Path: codebox.TransferOptInPath(stateDir, instance), FS: codebox.DefaultFS}
	records, err := store.Load()
	if err != nil {
		return 1, err
	}
	optIn := map[string]bool{}
	for rel := range records {
		optIn[rel] = true
	}

	openSealedHost := func() (*codebox.SealedGuestHost, error) {
		var rerr error
		inv, rerr = inv.EnsureRegistry()
		if rerr != nil {
			return nil, rerr
		}
		rtID, rerr := resolveSealedWorkspaceRuntimeID(inv.Registry, requestedRuntime)
		if rerr != nil {
			return nil, rerr
		}
		d, rerr := buildCoreDispatcher(inv, cfg, rtID, instance, "", projectRoot, overlay, false)
		if rerr != nil {
			return nil, rerr
		}
		inst, rerr := d.InspectionInstance(rtID)
		if rerr != nil {
			return nil, rerr
		}
		effectiveInst := instance
		if effectiveInst == "" {
			effectiveInst = defaultCoreInstanceName
		}
		return codebox.NewSealedGuestHost(cfg, effectiveInst, overlay, inst, true), nil
	}

	switch args[0] {
	case "status":
		return workspaceStatusCmd(cfg.WorkspaceDir, instance, records)
	case "sync":
		force := false
		for _, a := range args[1:] {
			if a == "--force" {
				force = true
				continue
			}
			// An unrecognized flag must not be ignored: `sync --forc` running
			// an unforced sync is the confusing half of a typo.
			return 2, errors.New(ui18n.Tf("workspace.sync.unknown_option", map[string]any{"Option": a}))
		}
		host, err := openSealedHost()
		if err != nil {
			return 1, err
		}
		if err := host.SyncGuestWorkspace(context.Background(), codebox.SyncOptions{Force: force, OptIn: optIn}); err != nil {
			return 1, err
		}
		return 0, nil
	case "allow":
		if len(args) != 2 {
			return 2, errors.New(ui18n.T("workspace.allow.requires_single_path"))
		}
		return workspaceAllowCmd(store, cfg.WorkspaceDir, args[1])
	case "deny":
		if len(args) != 2 {
			return 2, errors.New(ui18n.T("workspace.deny.requires_single_path"))
		}
		if err := store.Revoke(codebox.NormalizeTransferPath(args[1])); err != nil {
			return 1, err
		}
		fmt.Println(ui18n.Tf("workspace.deny.revoked", map[string]any{"Path": codebox.NormalizeTransferPath(args[1])}))
		return 0, nil
	case "export":
		out := ""
		if len(args) > 1 {
			if args[1] != "--out" {
				return 2, errors.New(ui18n.Tf("workspace.export.unknown_option", map[string]any{"Option": args[1]}))
			}
			if len(args) < 3 {
				return 2, errors.New(ui18n.T("workspace.export.out_requires_path"))
			}
			out = args[2]
			if len(args) > 3 {
				return 2, errors.New(ui18n.T("workspace.export.single_out_only"))
			}
		}
		host, err := openSealedHost()
		if err != nil {
			return 1, err
		}
		// A legacy guest's "no changes" does not cover committed work
		// (#313): say so before reporting an empty export.
		if warning, werr := host.GuestRecoveryWarning(context.Background()); werr == nil && warning != "" {
			fmt.Fprintln(os.Stderr, warning)
		}
		path, err := host.ExportGuestChanges(context.Background(), out)
		if err != nil {
			return 1, err
		}
		if path == "" {
			fmt.Println(ui18n.T("workspace.export.no_changes"))
			return 0, nil
		}
		fmt.Println(ui18n.Tf("workspace.export.written", map[string]any{"Path": path}))
		return 0, nil
	case "apply":
		applyAll := false
		for _, a := range args[1:] {
			if a == "--all" {
				applyAll = true
				continue
			}
			// An unrecognized flag must not be ignored: `apply --al`
			// skipping the review screen is the confusing half of a typo.
			return 2, errors.New(ui18n.Tf("workspace.apply.unknown_option", map[string]any{"Option": a}))
		}
		host, err := openSealedHost()
		if err != nil {
			return 1, err
		}
		return runWorkspaceApply(host, cfg.WorkspaceDir, instance, applyAll)
	case "recover":
		if len(args) != 1 {
			return 2, errors.New(ui18n.T("workspace.recover.no_options"))
		}
		inv, err = inv.EnsureRegistry()
		if err != nil {
			return 1, err
		}
		rtID, err := resolveSealedWorkspaceRuntimeID(inv.Registry, requestedRuntime)
		if err != nil {
			return 1, err
		}
		effectiveInst := instance
		if effectiveInst == "" {
			effectiveInst = defaultCoreInstanceName
		}
		guestHost := codebox.NewSealedGuestHost(cfg, effectiveInst, overlay, nil, true)
		if projectRoot != "" {
			if cerr := configureGatewayProjectSecretsWithInvocation(inv, guestHost, projectRoot); cerr != nil {
				fmt.Fprintln(os.Stderr, ui18n.Tf("workspace.recover.shared_secrets_warning", map[string]any{"Error": cerr}))
			}
		}
		launchCtx, err := buildCoreLaunchContext(inv, cfg, rtID, instance, "", projectRoot, overlay)
		if err != nil {
			return 1, err
		}
		d, err := core.NewDispatcher(inv.Registry, launchCtx,
			core.WithResolveRecoveryBindings(guestHost.ResolveRecoveryBindings),
		)
		if err != nil {
			return 1, err
		}
		if _, err := d.Recover(context.Background(), rtID); err != nil {
			return 1, err
		}
		return 0, nil
	default:
		return 2, errors.New(ui18n.Tf("workspace.unknown_command", map[string]any{"Command": args[0]}))
	}
}

// workspaceStatusCmd shows the transfer set. It is read-only: it resolves the
// filter over the host checkout and reports, without sending anything.
func workspaceStatusCmd(sourceDir, instance string, records map[string]codebox.TransferOptInRecord) (int, error) {
	optIn := map[string]bool{}
	for rel := range records {
		optIn[rel] = true
	}
	man, err := codebox.ResolveTransferSet(context.Background(), sourceDir, codebox.TransferOptions{OptIn: optIn})
	if err != nil {
		return 1, err
	}
	fmt.Printf("%s\n\n", ui18n.Tf("workspace.status.header", map[string]any{"Instance": instance}))
	fmt.Print(man.Summary())
	// The plan requires the user to SEE the filtered set, not just its size:
	// a review screen that only counts files cannot be reviewed.
	included := man.Included()
	if len(included) > 0 {
		fmt.Printf("\n%s\n", ui18n.T("workspace.status.crossing_header"))
		const maxListed = 200
		for i, e := range included {
			if i == maxListed {
				fmt.Printf("  %s\n", ui18n.Tf("workspace.status.more_files", map[string]any{"Count": len(included) - maxListed}))
				break
			}
			fmt.Printf("  %s (%s)\n", e.Rel, codebox.FormatByteSize(e.Size))
		}
	}
	if len(records) > 0 {
		fmt.Printf("\n%s\n", ui18n.T("workspace.status.opt_ins_header"))
		rels := make([]string, 0, len(records))
		for rel := range records {
			rels = append(rels, rel)
		}
		sort.Strings(rels)
		for _, rel := range rels {
			fmt.Printf("  %s\n", ui18n.Tf("workspace.status.opt_in_item", map[string]any{
				"Path":       rel,
				"RecordedAt": records[rel].RecordedAt,
			}))
		}
	}
	fmt.Printf("\n%s\n", ui18n.T("workspace.status.not_mounted_note"))
	return 0, nil
}

// workspaceAllowCmd records a per-file re-inclusion. The path must be a
// concrete file the filter refused: a blanket "include everything" is not an
// option, and a path that was not excluded needs no decision.
func workspaceAllowCmd(store codebox.TransferOptInStore, sourceDir, rawPath string) (int, error) {
	rel := codebox.NormalizeTransferPath(rawPath)
	if rel == "" {
		return 2, errors.New(ui18n.T("workspace.allow.requires_relative_path"))
	}
	// Resolve first so the decision is recorded against a path the filter
	// actually evaluated; an unknown path would create a rule that never
	// applies and silently mislead the next reader.
	man, err := codebox.ResolveTransferSet(context.Background(), sourceDir, codebox.TransferOptions{})
	if err != nil {
		return 1, err
	}
	var found *codebox.TransferEntry
	for _, e := range man.Entries {
		if e.Rel == rel {
			entry := e
			found = &entry
			break
		}
	}
	if found == nil {
		return 1, errors.New(ui18n.Tf("workspace.allow.not_in_transfer_set", map[string]any{"Path": rel}))
	}
	if found.Included {
		fmt.Println(ui18n.Tf("workspace.allow.already_included", map[string]any{"Path": rel}))
		return 0, nil
	}
	if !found.Overridable {
		return 1, errors.New(ui18n.Tf("workspace.allow.structural_exclusion", map[string]any{
			"Path":   rel,
			"Reason": found.Reason,
		}))
	}
	if err := store.Allow(rel, found.Reason); err != nil {
		return 1, err
	}
	fmt.Println(ui18n.Tf("workspace.allow.recorded", map[string]any{
		"Path":   rel,
		"Reason": found.Reason,
	}))
	return 0, nil
}
