package main

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
)

func stubMCPProject(t *testing.T, ids []string) {
	t.Helper()
	root := t.TempDir()
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{MCPConnectors: ids}); err != nil {
		t.Fatal(err)
	}
	old := discoverMCPProjectRootFn
	discoverMCPProjectRootFn = func() (string, error) { return root, nil }
	t.Cleanup(func() { discoverMCPProjectRootFn = old })
}

func TestMCPStatusWithoutManagedConnectorsDoesNotProbe(t *testing.T) {
	stubMCPProject(t, nil)
	oldProbe := probeRemoteMCPFn
	probeCalls := 0
	probeRemoteMCPFn = func(context.Context, *http.Client, codebox.MCPConnector) codebox.MCPHealth {
		probeCalls++
		return codebox.MCPHealth{}
	}
	t.Cleanup(func() { probeRemoteMCPFn = oldProbe })
	out := captureStdout(t, func() {
		if code, err := mcpCommand([]string{"status"}); code != 0 || err != nil || probeCalls != 0 {
			t.Fatalf("mcp status: code=%d err=%v probes=%d", code, err, probeCalls)
		}
	})
	if !strings.Contains(out, "No managed MCP configured.") {
		t.Fatalf("mcp status output = %q, want empty notice", out)
	}
}

func TestMCPStatusReturnsFailureForUnverifiedEndpoint(t *testing.T) {
	stubMCPProject(t, []string{"data-gouv"})
	oldProbe := probeRemoteMCPFn
	probeRemoteMCPFn = func(context.Context, *http.Client, codebox.MCPConnector) codebox.MCPHealth {
		return codebox.MCPHealth{State: codebox.MCPOffline, Detail: "offline"}
	}
	t.Cleanup(func() { probeRemoteMCPFn = oldProbe })
	var code int
	var err error
	out := captureStdout(t, func() {
		code, err = mcpCommand([]string{"status"})
	})
	if code != 1 || err == nil {
		t.Fatalf("mcp status: code=%d err=%v, want verification failure", code, err)
	}
	if !strings.Contains(err.Error(), "one or more remote MCP servers could not be verified") {
		t.Fatalf("mcp status err = %v, want English verification error", err)
	}
	if !strings.Contains(out, "configured ->") {
		t.Fatalf("mcp status output = %q, want configured status line", out)
	}
}

func TestMCPStatusDoesNotProbeGuestLocalOrWithdrawnServersFromHost(t *testing.T) {
	stubMCPProject(t, []string{"playwright", "chrome-devtools"})
	oldProbe := probeRemoteMCPFn
	probeCalls := 0
	probeRemoteMCPFn = func(context.Context, *http.Client, codebox.MCPConnector) codebox.MCPHealth {
		probeCalls++
		return codebox.MCPHealth{State: codebox.MCPVerified}
	}
	t.Cleanup(func() { probeRemoteMCPFn = oldProbe })
	out := captureStdout(t, func() {
		if code, err := mcpCommand([]string{"status"}); code != 0 || err != nil || probeCalls != 0 {
			t.Fatalf("mcp status: code=%d err=%v probes=%d", code, err, probeCalls)
		}
	})
	if !strings.Contains(out, "local to the sandbox, configured") {
		t.Fatalf("mcp status output = %q, want browser local notice", out)
	}
	playwrightReason, ok := codebox.RemovedMCPReason("playwright")
	if !ok || !strings.Contains(out, "inactive: "+playwrightReason) {
		t.Fatalf("mcp status output = %q, want withdrawn server notice %q", out, playwrightReason)
	}
}
