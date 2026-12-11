package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
)

var discoverMCPProjectRootFn = func() (string, error) {
	project, err := codebox.DiscoverProject(".")
	if err != nil {
		return "", err
	}
	return project.Root, nil
}

var probeRemoteMCPFn = codebox.ProbeRemoteMCP

func mcpCommand(args []string) (int, error) {
	if len(args) != 1 || args[0] != "status" {
		return 2, errors.New(ui18n.T("mcp_cmd.usage"))
	}
	projectRoot, err := discoverMCPProjectRootFn()
	if err != nil {
		return 1, err
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectRoot))
	if err != nil {
		return 1, err
	}
	ids, err := codebox.ValidateMCPConnectorIDs(manifest.MCPConnectors)
	if err != nil {
		return 1, err
	}
	if len(ids) == 0 {
		fmt.Println(ui18n.T("mcp_cmd.none_configured"))
		return 0, nil
	}
	failed := false
	for _, id := range ids {
		if browser, ok := codebox.BrowserMCPByID(id); ok {
			fmt.Fprintf(os.Stdout, "%-16s %s\n", id, ui18n.Tf("mcp_cmd.browser_local", map[string]any{
				"Package": browser.Package,
				"Version": browser.Version,
			}))
			continue
		}
		if reason, removed := codebox.RemovedMCPReason(id); removed {
			fmt.Fprintf(os.Stdout, "%-16s %s\n", id, ui18n.Tf("mcp_cmd.removed", map[string]any{
				"Reason": reason,
			}))
			continue
		}
		connector := connectorByID(id)
		health := probeRemoteMCPFn(context.Background(), nil, connector)
		fmt.Fprintf(os.Stdout, "%-10s %-28s %s\n", id, connector.Endpoint, ui18n.Tf("mcp_cmd.remote_status", map[string]any{
			"State":  health.State,
			"Action": connector.HealthAction,
			"Detail": health.Detail,
		}))
		if health.State != codebox.MCPVerified {
			failed = true
		}
	}
	if failed {
		return 1, errors.New(ui18n.T("mcp_cmd.remote_verification_failed"))
	}
	return 0, nil
}

func connectorByID(id string) codebox.MCPConnector {
	for _, connector := range codebox.MCPConnectors() {
		if connector.ID == id {
			return connector
		}
	}
	return codebox.MCPConnector{}
}
