package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"

	"charm.land/huh/v2"
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
	"github.com/etalab-ia/codebox/packages/plugins"
)

// exitIsTTYFn is the terminal probe for the exit screen and the apply flow.
// It is a var so tests can drive the interactive branches without a terminal,
// the same pattern as stdinIsTTYFn.
var exitIsTTYFn = isTTY

// exitScreen closes an agent session (issue #174). It replaces the old
// "Stop the runtime?" question with three blocks: the agent's unrecovered
// work and how to recover it, the stop question with the cost of each
// answer, and the resume command. The word "runtime" never appears: the user
// manages a session and a machine, not an implementation detail.
func exitScreen(ctx context.Context, d *core.Dispatcher, sealedHost *codebox.SealedGuestHost, cfg codebox.Config, runtimeID, instance string, launch *codebox.LaunchUX) {
	if d == nil {
		return
	}
	inst, err := d.InspectionInstance(runtimeID)
	if err != nil {
		return
	}
	running := false
	if inst != nil {
		if r, err := inst.IsRunning(ctx); err == nil {
			running = r
		}
	}
	fmt.Println("\n" + ui18n.T("exit.session_ended"))
	if !running {
		fmt.Println(ui18n.T("exit.resume_hint"))
		return
	}
	// Only sealed-workspace guests hold work worth recovering; mounted-workspace
	// runtimes get the stop question without the recovery block.
	if sealedHost != nil {
		sealedHost.BindInstance(inst)
		exitRecoveryBlock(ctx, sealedHost, instance, cfg.WorkspaceDir)
	}
	exitStopQuestion(ctx, inst, cfg, codebox.Runtime(runtimeID), launch)
	fmt.Println(ui18n.T("exit.resume_hint"))
}

// guestBranchLine renders the branch report of the exit screen (#306). It
// returns "" when there is nothing to report. The states stay distinct:
// pushed with a draft or ready PR, pushed with an UNVERIFIED PR state (gh or
// network unavailable is not "no PR"), pushed without a PR, and a branch
// created but never pushed.
func guestBranchLine(status codebox.GuestBranchStatus) string {
	switch {
	case status.Pushed && status.PRURL != "" && status.PRDraft:
		return ui18n.Tf("exit.branch.pushed_draft_pr", map[string]any{"Branch": status.Branch, "URL": status.PRURL})
	case status.Pushed && status.PRURL != "":
		return ui18n.Tf("exit.branch.pushed_pr", map[string]any{"Branch": status.Branch, "URL": status.PRURL})
	case status.Pushed && !status.PRKnown:
		return ui18n.Tf("exit.branch.pushed_pr_unverified", map[string]any{"Branch": status.Branch})
	case status.Pushed:
		return ui18n.Tf("exit.branch.pushed", map[string]any{"Branch": status.Branch})
	case status.Branch != "":
		return ui18n.Tf("exit.branch.unpushed", map[string]any{"Branch": status.Branch})
	default:
		return ""
	}
}

// exitRecoveryBlock reports the agent's pushed branch and unrecovered work,
// and offers to run the recovery command (issue #174). It prints nothing
// when there is nothing to report. A branch read failure is reported on
// stderr, never silently read as "nothing pushed" (#306).
func exitRecoveryBlock(ctx context.Context, host *codebox.SealedGuestHost, instance, sourceDir string) {
	status, err := host.GuestBranchStatus(ctx)
	if err != nil {
		status = codebox.GuestBranchStatus{}
		fmt.Fprintln(os.Stderr, ui18n.T("exit.err.read_branches"))
	} else if line := guestBranchLine(status); line != "" {
		fmt.Println(line)
	}
	// A legacy guest has no recovery base: a clean tree there does NOT mean
	// all work is recovered, because committed guest work is invisible to
	// the legacy diff (#313). Say so instead of implying a full recovery.
	if warning, werr := host.GuestRecoveryWarning(ctx); werr == nil && warning != "" {
		fmt.Fprintln(os.Stderr, warning)
	}
	unrecovered, err := host.UnrecoveredGuestChangesForExit(ctx, status)
	if err != nil {
		// A read failure must not read as "nothing to recover": the work is
		// still in the isolated machine, and only the reading failed.
		fmt.Fprintln(os.Stderr, ui18n.T("exit.err.read_changes"))
		return
	}
	if len(unrecovered) == 0 {
		return
	}
	if !exitIsTTYFn() {
		fmt.Println(ui18n.Tp("exit.unrecovered_non_tty", len(unrecovered), nil))
		return
	}
	choice, err := exitRecoveryChoiceFn(len(unrecovered))
	if err != nil || choice != "apply" {
		return
	}
	if _, err := runWorkspaceApply(host, sourceDir, instance, false); err != nil {
		fmt.Fprintln(os.Stderr, ui18n.Tf("exit.err.recovery_failed", map[string]any{"Err": err}))
	}
}

// exitRecoveryChoiceFn asks the recovery question (issue #174, verbatim
// options). It is a var so tests can drive the flow without a terminal.
var exitRecoveryChoiceFn = func(count int) (string, error) {
	choice := "later"
	err := huhRun(huh.NewForm(huh.NewGroup(
		huh.NewSelect[string]().
			Title(ui18n.Tp("exit.recovery_prompt.title", count, nil)).
			Options(
				huh.NewOption(ui18n.T("exit.recovery_prompt.apply"), "apply"),
				huh.NewOption(ui18n.T("exit.recovery_prompt.later"), "later"),
			).Value(&choice),
	)))
	return choice, err
}

// exitStopQuestion asks whether to stop the isolated machine, printing the
// cost of each answer (issue #174). The default keeps it running: the resume
// is immediate, at the price of the reserved memory.
func exitStopQuestion(ctx context.Context, inst plugins.RuntimeInstance, cfg codebox.Config, rt codebox.Runtime, launch *codebox.LaunchUX) {
	if !exitIsTTYFn() {
		fmt.Println(ui18n.T("exit.stop.non_tty_running"))
		return
	}
	keep := ui18n.T("exit.stop.keep")
	if mem := reservedMemoryPhrase(cfg, rt); mem != "" {
		keep = ui18n.Tf("exit.stop.keep_with_memory", map[string]any{"Memory": mem})
	}
	stop := ui18n.T("exit.stop.yes")
	if dur := resumeDurationPhrase(rt, launch); dur != "" {
		stop = ui18n.Tf("exit.stop.yes_with_duration", map[string]any{"Duration": dur})
	}
	if wizardHuhFn() {
		stopNow, err := huhConfirm(ui18n.T("exit.stop.title"), keep+"\n"+stop, false)
		if err == nil && stopNow {
			if err := inst.Stop(ctx); err != nil {
				fmt.Fprintln(os.Stderr, ui18n.Tf("exit.stop.failed", map[string]any{"Err": err}))
				return
			}
			fmt.Println(ui18n.T("exit.stop.stopped"))
		} else {
			fmt.Println(ui18n.T("exit.stop.kept_running"))
		}
		return
	}
	fmt.Println("\n" + ui18n.T("exit.stop.title"))
	fmt.Println("  " + keep)
	fmt.Println("  " + stop)
	switch strings.ToLower(strings.TrimSpace(exitStopPromptFn())) {
	case "o", "oui", "y", "yes":
		if err := inst.Stop(ctx); err != nil {
			fmt.Fprintln(os.Stderr, ui18n.Tf("exit.stop.failed", map[string]any{"Err": err}))
			return
		}
		fmt.Println(ui18n.T("exit.stop.stopped"))
	default:
		fmt.Println(ui18n.T("exit.stop.kept_running"))
	}
}

// exitStopPromptFn prints the localized yes/no prompt and reads the answer. It
// is a var so tests can answer without a terminal.
var exitStopPromptFn = func() string {
	fmt.Print(ui18n.T("cli.prompt.yn"))
	reply, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return reply
}

// reservedMemoryPhrase names the memory the isolated machine keeps reserved
// while it stays running, or "" when the runtime does not report one.
func reservedMemoryPhrase(cfg codebox.Config, rt codebox.Runtime) string {
	switch rt {
	case codebox.RuntimeMicrosandbox:
		return formatMemoryMB(cfg.MemoryMB)
	case codebox.RuntimeAgentVM:
		if cfg.AgentVMMemoryGB <= 0 {
			return ""
		}
		return ui18n.Tf("exit.memory.gb_whole", map[string]any{"Whole": cfg.AgentVMMemoryGB})
	}
	return ""
}

// formatMemoryMB renders a megabyte figure in the active locale: whole
// gibibytes as "4 GB" / "4 Go", fractions with the locale decimal separator.
func formatMemoryMB(mb int) string {
	if mb <= 0 {
		return ""
	}
	if mb%1024 == 0 {
		return ui18n.Tf("exit.memory.gb_whole", map[string]any{"Whole": mb / 1024})
	}
	frac := (mb % 1024) * 10 / 1024
	if frac == 0 {
		return ui18n.Tf("exit.memory.gb_whole", map[string]any{"Whole": mb / 1024})
	}
	return ui18n.Tf("exit.memory.gb_frac", map[string]any{"Whole": mb / 1024, "Frac": frac})
}

// resumeDurationPhrase names the cost of the next cold resume, or "" when
// this runtime has none to announce. A microsandbox resume that this machine
// has not measured yet uses the issue's default figure rather than
// pretending to know better. launch is nil when attaching to an
// already-running machine, which is exactly the unmeasured case.
func resumeDurationPhrase(rt codebox.Runtime, launch *codebox.LaunchUX) string {
	if rt != codebox.RuntimeMicrosandbox {
		return ""
	}
	if launch == nil || launch.TimingKey == "" || launch.TimingStore == nil {
		return ui18n.T("exit.resume.default_duration")
	}
	if _, _, ok := launch.TimingStore.Observation(launch.TimingKey, codebox.LaunchWarm); !ok {
		return ui18n.T("exit.resume.default_duration")
	}
	return codebox.LaunchDurationPhrase(launch.TimingStore, launch.TimingKey, codebox.LaunchWarm)
}
