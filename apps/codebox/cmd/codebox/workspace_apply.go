package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"charm.land/huh/v2"
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
)

// runWorkspaceApply implements `codebox workspace apply` (issue #173): it
// brings the agent's changes from the isolated machine back into the host
// folder. The list is shown before anything is written, every file is
// appliable on its own, and a file the host also modified is never
// overwritten — its patch is preserved for a manual application instead.
// A file already recovered once is brought to the guest's current content
// directly when the host still sits at the recovered baseline.
//
// The screen texts are the issue's, verbatim.
func runWorkspaceApply(host *codebox.SealedGuestHost, sourceDir, instance string, applyAll bool) (int, error) {
	ctx := context.Background()
	stateDir := codebox.DefaultStateDir()
	optInStore := codebox.TransferOptInStore{Path: codebox.TransferOptInPath(stateDir, instance), FS: codebox.DefaultFS}
	records, err := optInStore.Load()
	if err != nil {
		return 1, err
	}
	optIn := map[string]bool{}
	for rel := range records {
		optIn[rel] = true
	}

	review, err := host.PrepareApplyReview(ctx, sourceDir, optIn)
	if err != nil {
		return 1, err
	}
	// A legacy guest's "no changes" does not cover committed work (#313).
	if warning, werr := host.GuestRecoveryWarning(ctx); werr == nil && warning != "" {
		fmt.Fprintln(os.Stderr, warning)
	}
	if len(review.Changes) == 0 {
		fmt.Println(ui18n.T("workspace.apply.no_changes"))
		return 0, nil
	}
	fmt.Print(formatApplyList(review.Changes, review.Recovered, review.Refused))
	applicable := review.Applicable()
	if len(applicable) == 0 {
		fmt.Printf("\n%s\n", ui18n.T("workspace.apply.nothing_to_apply"))
		return 0, nil
	}

	selected := applicable
	if !applyAll && exitIsTTYFn() {
		choice, err := workspaceApplyChoiceFn()
		if err != nil {
			// An aborted question applies nothing; the changes stay in the
			// isolated machine and the command can be run again.
			fmt.Printf("\n%s\n", ui18n.T("workspace.apply.none_applied"))
			return 0, nil
		}
		switch choice {
		case "all":
		case "detail":
			selected, err = workspaceApplyDetailFn(applicable)
			if err != nil {
				fmt.Printf("\n%s\n", ui18n.T("workspace.apply.none_applied"))
				return 0, nil
			}
			if len(selected) == 0 {
				fmt.Printf("\n%s\n", ui18n.T("workspace.apply.none_selected"))
				return 0, nil
			}
		default: // "none"
			return 0, nil
		}
	}

	codebox.SortGuestChanges(selected)
	applied, conflicted, err := host.ApplySelectedChanges(ctx, sourceDir, selected)
	if err != nil {
		return 1, err
	}
	preservePath := ""
	if len(conflicted) > 0 {
		// Synthetic changes carry no patch: preserving them would
		// write an empty entry and print a misleading "patch kept"
		// line for work the user can only redo by hand.
		patchable := make([]codebox.GuestChange, 0, len(conflicted))
		for _, c := range conflicted {
			if !c.Synthetic {
				patchable = append(patchable, c)
			}
		}
		preservePath, err = codebox.PreserveUnappliedPatches(stateDir, instance, patchable)
		if err != nil {
			return 1, err
		}
	}

	if len(applied) > 0 {
		fmt.Printf("\n%s\n", ui18n.Tp("workspace.apply.applied_count", len(applied), nil))
	}
	for _, c := range conflicted {
		fmt.Printf("\n%s\n", ui18n.Tf("workspace.apply.conflicted", map[string]any{"Path": c.Rel}))
	}
	if preservePath != "" {
		fmt.Println(ui18n.Tf("workspace.apply.patch_preserved", map[string]any{"Path": preservePath}))
	}
	for _, c := range review.Changes {
		if reason := review.Refused[c.Rel]; reason != "" {
			fmt.Printf("\n%s\n", ui18n.Tf("workspace.apply.refused", map[string]any{
				"Path":   c.Rel,
				"Reason": reason,
			}))
		}
	}
	return 0, nil
}

// formatApplyList renders the file list of the apply screen (issue #173):
// one line per modified file, with its status marker and line counts, and a
// note for the files that cannot be applied.
func formatApplyList(changes []codebox.GuestChange, recovered map[string]bool, refused map[string]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n", ui18n.Tp("workspace.apply.list_header", len(changes), nil))
	width := 0
	for _, c := range changes {
		if len(c.Rel) > width {
			width = len(c.Rel)
		}
	}
	for _, c := range changes {
		fmt.Fprintf(&b, "  %s %-*s %s", guestChangeMarker(c.Status), width, c.Rel, guestChangeCounts(c))
		if recovered[c.Rel] {
			b.WriteString("   " + ui18n.T("workspace.apply.already_recovered"))
		} else if reason := refused[c.Rel]; reason != "" {
			b.WriteString("   " + ui18n.Tf("workspace.apply.excluded_tag", map[string]any{"Reason": reason}))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func guestChangeMarker(status byte) string {
	switch status {
	case 'A':
		return "+"
	case 'D':
		return "-"
	default:
		return "~"
	}
}

func guestChangeCounts(c codebox.GuestChange) string {
	if c.Binary {
		return ui18n.T("workspace.apply.binary")
	}
	if c.Synthetic {
		return ui18n.T("workspace.apply.restored")
	}
	return fmt.Sprintf("+%d −%d", c.Additions, c.Deletions)
}

// workspaceApplyChoiceFn asks the main question of the apply screen. It is a
// var so tests can drive the flow without a terminal.
var workspaceApplyChoiceFn = func() (string, error) {
	choice := "all"
	err := huhRun(huh.NewForm(huh.NewGroup(
		huh.NewSelect[string]().
			Options(
				huh.NewOption(ui18n.T("workspace.apply.option_all"), "all"),
				huh.NewOption(ui18n.T("workspace.apply.option_detail"), "detail"),
				huh.NewOption(ui18n.T("workspace.apply.option_none"), "none"),
			).Value(&choice),
	)))
	return choice, err
}

// workspaceApplyDetailFn asks the per-file question after selecting the detail view.
// Every applicable file starts selected: the screen's default is to apply
// everything, and the detail view narrows it down.
var workspaceApplyDetailFn = func(applicable []codebox.GuestChange) ([]codebox.GuestChange, error) {
	selected := make([]string, 0, len(applicable))
	options := make([]huh.Option[string], 0, len(applicable))
	for _, c := range applicable {
		options = append(options, huh.NewOption(fmt.Sprintf("%s (%s)", c.Rel, guestChangeCounts(c)), c.Rel))
		selected = append(selected, c.Rel)
	}
	err := huhRun(huh.NewForm(huh.NewGroup(
		keepMultiSelectCursorOnResize(huh.NewMultiSelect[string]().Title(ui18n.T("workspace.apply.detail_title")).Height(len(options) + 10).Options(options...).Value(&selected)),
	)))
	if err != nil {
		return nil, err
	}
	var out []codebox.GuestChange
	for _, rel := range selected {
		for _, c := range applicable {
			if c.Rel == rel {
				out = append(out, c)
				break
			}
		}
	}
	return out, nil
}
