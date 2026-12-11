package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"charm.land/huh/v2"
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
)

var launchTrustTTYFn = isTTY
var launchTrustChoiceFn = func(detail string) (string, error) {
	choice := "quit"
	err := huhRun(huh.NewForm(huh.NewGroup(
		huh.NewSelect[string]().Title(ui18n.T("trust.launch_prompt.title")).
			Description(detail).Options(
			huh.NewOption(ui18n.T("trust.launch_prompt.approve"), "approve"),
			huh.NewOption(ui18n.T("trust.launch_prompt.detail"), "detail"),
			huh.NewOption(ui18n.T("trust.launch_prompt.quit"), "quit"),
		).Value(&choice),
	)))
	return choice, err
}

func approveLaunchInputs(root string, inputs []codebox.UnapprovedInput) error {
	var paths []string
	for _, input := range inputs {
		paths = append(paths, input.Path+" ("+input.Reason+")")
	}
	declared, err := codebox.DiscoverProjectExecutionInputs(root)
	if err != nil {
		return err
	}
	for _, plugin := range declared.Plugins {
		paths = append(paths, ui18n.Tf("trust.detail.plugin", map[string]any{"Value": plugin}))
	}
	for _, command := range declared.MCPCommands {
		paths = append(paths, ui18n.Tf("trust.detail.mcp_command", map[string]any{"Value": command}))
	}
	for _, endpoint := range declared.MCPEndpoints {
		paths = append(paths, ui18n.Tf("trust.detail.mcp_endpoint", map[string]any{"Value": endpoint}))
	}
	detail := ui18n.Tp("trust.launch_prompt.summary", len(inputs), nil)
	for {
		choice, err := launchTrustChoiceFn(detail)
		if err != nil {
			return err
		}
		switch choice {
		case "approve":
			return codebox.ApproveReviewedInputs(codebox.DefaultFS, codebox.DefaultStateDir(), root, inputs)
		case "detail":
			detail = strings.Join(paths, "\n")
		default:
			return errors.New(ui18n.T("trust.launch_cancelled"))
		}
	}
}

// trustCmd implements `codebox trust <subcommand>` (P10): the host-local
// approval of execution-relevant project inputs (OpenCode project and
// auto-discovered plugins, MCP server commands, Pi project extensions and
// settings). The record lives in host state keyed by the canonical project
// root and content hashes — never in the repository.
//
//	trust status    # what is declared, what is approved, what changed
//	trust approve   # record approval for the current content of every input
func trustCmd(args []string, projectRoot string) (int, error) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, ui18n.T("trust.usage"))
		return 2, nil
	}
	switch args[0] {
	case "status":
		return trustStatusCmd(projectRoot)
	case "approve":
		if err := codebox.ApproveExecutionInputs(codebox.DefaultFS, codebox.DefaultStateDir(), projectRoot); err != nil {
			return 1, err
		}
		fmt.Println(ui18n.T("trust.approved"))
		fmt.Println(ui18n.T("trust.approved_note"))
		return 0, nil
	default:
		return 2, errors.New(ui18n.Tf("trust.unknown_command", map[string]any{"Command": args[0]}))
	}
}

// trustStatusCmd reports the declared execution inputs and their approval
// state, without creating or changing anything.
func trustStatusCmd(projectRoot string) (int, error) {
	inputs, err := codebox.DiscoverProjectExecutionInputs(projectRoot)
	if err != nil {
		return 1, err
	}
	unapproved, err := codebox.DiscoverUnapprovedInputs(codebox.DefaultFS, codebox.DefaultStateDir(), projectRoot)
	if err != nil {
		return 1, err
	}
	if len(inputs.ExecutionInputPaths(projectRoot)) == 0 {
		fmt.Println(ui18n.T("trust.status.none"))
		return 0, nil
	}
	fmt.Println(ui18n.T("trust.status.header"))
	if inputs.ConfigPath != "" && (len(inputs.Plugins) > 0 || len(inputs.MCPCommands) > 0) {
		for _, p := range inputs.Plugins {
			fmt.Printf("  %s\n", ui18n.Tf("trust.status.declared_plugin", map[string]any{"Value": p}))
		}
		for _, c := range inputs.MCPCommands {
			fmt.Printf("  %s\n", ui18n.Tf("trust.status.declared_mcp_command", map[string]any{"Value": c}))
		}
		fmt.Printf("  %s\n", ui18n.Tf("trust.status.config_hash_note", map[string]any{"Path": inputs.ConfigPath}))
	}
	for _, p := range inputs.AutoDiscoveredPlugins {
		fmt.Printf("  %s\n", ui18n.Tf("trust.status.autodiscovered_plugin", map[string]any{"Value": p}))
	}
	if inputs.PiProjectConfig != "" {
		fmt.Printf("  %s\n", ui18n.Tf("trust.status.pi_project_config", map[string]any{"Path": inputs.PiProjectConfig}))
	}
	for _, p := range inputs.PiAutoDiscoveredExtensions {
		fmt.Printf("  %s\n", ui18n.Tf("trust.status.pi_autodiscovered_extension", map[string]any{"Path": p}))
	}
	for _, p := range inputs.PiDeclaredCodeFiles {
		fmt.Printf("  %s\n", ui18n.Tf("trust.status.pi_declared_code", map[string]any{"Path": p}))
	}
	if len(unapproved) == 0 {
		fmt.Println(ui18n.T("trust.status.all_approved"))
		return 0, nil
	}
	fmt.Println(ui18n.T("trust.status.approval_required"))
	for _, u := range unapproved {
		fmt.Printf("  %s (%s)\n", u.Path, u.Reason)
	}
	return 0, nil
}
