package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
	"github.com/etalab-ia/codebox/packages/plugins"
)

// PluginAxisReport is the JSON representation of one compiled-in plugin entry
// produced by `codebox plugins --json`.
type PluginAxisReport struct {
	ID           string   `json:"id"`
	DisplayName  string   `json:"displayName"`
	Description  string   `json:"description,omitempty"`
	Platforms    []string `json:"platforms,omitempty"`
	Supported    bool     `json:"supported"`
	Default      bool     `json:"default,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
	TrustNotice  string   `json:"trustNotice,omitempty"`
}

// PluginsReport captures the compiled-in plugin inventory and active defaults
// for the current binary and host OS.
type PluginsReport struct {
	GOOS             string             `json:"goos"`
	Runtimes         []PluginAxisReport `json:"runtimes"`
	Agents           []PluginAxisReport `json:"agents"`
	Providers        []PluginAxisReport `json:"providers"`
	CredentialStores []PluginAxisReport `json:"credentialStores"`
	SecretSources    []PluginAxisReport `json:"secretSources"`
}

func pluginsCmd(args []string) (int, error) {
	inv, err := newDefaultInvocation()
	if err != nil {
		return 1, err
	}
	return pluginsCmdWithInvocation(inv, args)
}

func pluginsCmdWithInvocation(inv InvocationContext, args []string) (int, error) {
	jsonOut := false
	for _, a := range args {
		switch a {
		case "--json":
			jsonOut = true
		case "-h", "--help":
			fmt.Println(ui18n.T("plugins_cmd.usage"))
			fmt.Println(ui18n.T("plugins_cmd.help_summary"))
			return 0, nil
		default:
			return 2, errors.New(ui18n.Tf("plugins_cmd.unknown_option", map[string]any{"Option": a}))
		}
	}
	inv, err := inv.EnsureRegistry()
	if err != nil {
		return 1, err
	}
	return writePluginsReport(os.Stdout, inv.Registry, jsonOut)
}

func buildPluginsReport(reg *plugins.Registry) PluginsReport {
	goos := reg.GOOS()
	report := PluginsReport{
		GOOS:             goos,
		Runtimes:         []PluginAxisReport{},
		Agents:           []PluginAxisReport{},
		Providers:        []PluginAxisReport{},
		CredentialStores: []PluginAxisReport{},
		SecretSources:    []PluginAxisReport{},
	}

	defRT := ""
	if p, err := reg.DefaultRuntime(); err == nil {
		defRT = p.Meta().ID
	}
	for _, rt := range reg.AllRuntimes() {
		meta := rt.Meta()
		report.Runtimes = append(report.Runtimes, PluginAxisReport{
			ID:           meta.ID,
			DisplayName:  meta.DisplayName,
			Description:  meta.Description,
			Platforms:    append([]string(nil), meta.Platforms...),
			Supported:    meta.SupportsPlatform(goos),
			Default:      meta.ID == defRT,
			Capabilities: runtimeCapabilityTags(rt.Capabilities()),
			TrustNotice:  meta.TrustNotice,
		})
	}

	defAg := ""
	if p, err := reg.DefaultAgent(); err == nil {
		defAg = p.Meta().ID
	}
	for _, ag := range reg.AllAgents() {
		meta := ag.Meta()
		report.Agents = append(report.Agents, PluginAxisReport{
			ID:           meta.ID,
			DisplayName:  meta.DisplayName,
			Description:  meta.Description,
			Platforms:    append([]string(nil), meta.Platforms...),
			Supported:    meta.SupportsPlatform(goos),
			Default:      meta.ID == defAg,
			Capabilities: agentCapabilityTags(ag.Capabilities()),
			TrustNotice:  meta.TrustNotice,
		})
	}

	defProv := ""
	if p, err := reg.DefaultProvider(); err == nil {
		defProv = p.Meta().ID
	}
	for _, prov := range reg.AllProviders() {
		meta := prov.Meta()
		report.Providers = append(report.Providers, PluginAxisReport{
			ID:           meta.ID,
			DisplayName:  meta.DisplayName,
			Description:  meta.Description,
			Platforms:    append([]string(nil), meta.Platforms...),
			Supported:    meta.SupportsPlatform(goos),
			Default:      meta.ID == defProv,
			Capabilities: providerCapabilityTags(prov.Capabilities()),
			TrustNotice:  meta.TrustNotice,
		})
	}

	defStore := ""
	if reg.Defaults().CredentialStore != "" {
		if p, err := reg.DefaultCredentialStore(); err == nil {
			defStore = p.Meta().ID
		}
	} else if ordered := core.OrderedCredentialStores(reg); len(ordered) > 0 {
		defStore = ordered[0].Meta().ID
	}
	for _, st := range reg.AllCredentialStores() {
		meta := st.Meta()
		caps := []string{ui18n.Tf("plugins_cmd.cap.priority", map[string]any{"Priority": st.Priority()})}
		if st.Capabilities().Native {
			caps = append(caps, ui18n.T("plugins_cmd.cap.native_store"))
		}
		if st.Capabilities().RequiresConsent {
			caps = append(caps, ui18n.T("plugins_cmd.cap.requires_consent"))
		}
		report.CredentialStores = append(report.CredentialStores, PluginAxisReport{
			ID:           meta.ID,
			DisplayName:  meta.DisplayName,
			Description:  meta.Description,
			Platforms:    append([]string(nil), meta.Platforms...),
			Supported:    meta.SupportsPlatform(goos),
			Default:      meta.ID == defStore,
			Capabilities: caps,
			TrustNotice:  meta.TrustNotice,
		})
	}

	defSrc := ""
	if p, err := reg.DefaultSecretSource(); err == nil {
		defSrc = p.Meta().ID
	}
	for _, src := range reg.AllSecretSources() {
		meta := src.Meta()
		var caps []string
		if src.Capabilities().Remote {
			caps = append(caps, ui18n.T("plugins_cmd.cap.remote"))
		} else {
			caps = append(caps, ui18n.T("plugins_cmd.cap.local"))
		}
		report.SecretSources = append(report.SecretSources, PluginAxisReport{
			ID:           meta.ID,
			DisplayName:  meta.DisplayName,
			Description:  meta.Description,
			Platforms:    append([]string(nil), meta.Platforms...),
			Supported:    meta.SupportsPlatform(goos),
			Default:      meta.ID == defSrc,
			Capabilities: caps,
			TrustNotice:  meta.TrustNotice,
		})
	}

	return report
}

func writePluginsReport(w io.Writer, reg *plugins.Registry, jsonOut bool) (int, error) {
	report := buildPluginsReport(reg)
	if jsonOut {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return 1, err
		}
		_, err = fmt.Fprintln(w, string(data))
		if err != nil {
			return 1, err
		}
		return 0, nil
	}

	sections := []struct {
		title string
		items []PluginAxisReport
	}{
		{ui18n.T("plugins_cmd.section.runtimes"), report.Runtimes},
		{ui18n.T("plugins_cmd.section.agents"), report.Agents},
		{ui18n.T("plugins_cmd.section.providers"), report.Providers},
		{ui18n.T("plugins_cmd.section.credential_stores"), report.CredentialStores},
		{ui18n.T("plugins_cmd.section.secret_sources"), report.SecretSources},
	}

	_, _ = fmt.Fprintln(w, ui18n.Tf("plugins_cmd.header", map[string]any{"GOOS": report.GOOS}))
	for _, sec := range sections {
		_, _ = fmt.Fprintf(w, "\n%s\n", ui18n.Tf("plugins_cmd.section_heading", map[string]any{"Title": sec.title}))
		if len(sec.items) == 0 {
			_, _ = fmt.Fprintf(w, "  %s\n", ui18n.T("plugins_cmd.none"))
			continue
		}
		for _, item := range sec.items {
			var tags []string
			if item.Default {
				tags = append(tags, ui18n.T("plugins_cmd.tag.default"))
			}
			if !item.Supported {
				tags = append(tags, ui18n.Tf("plugins_cmd.tag.unsupported_os", map[string]any{"GOOS": report.GOOS}))
			}
			suffix := ""
			if len(tags) > 0 {
				suffix = " [" + strings.Join(tags, ", ") + "]"
			}
			_, _ = fmt.Fprintf(w, "  - %s (%s)%s\n", item.ID, item.DisplayName, suffix)
			if item.Description != "" {
				_, _ = fmt.Fprintf(w, "      %s\n", item.Description)
			}
			if len(item.Capabilities) > 0 {
				_, _ = fmt.Fprintf(w, "      %s\n", ui18n.Tf("plugins_cmd.capabilities_line", map[string]any{"Capabilities": strings.Join(item.Capabilities, ", ")}))
			}
		}
	}
	return 0, nil
}

func runtimeCapabilityTags(c plugins.RuntimeCapabilities) []string {
	tags := []string{
		"workspace=" + string(c.WorkspaceMode),
		"transport=" + string(c.SecretTransport),
	}
	if c.SupportsBackendMode {
		tags = append(tags, "backend")
	}
	if c.SupportsNonTTYStream {
		tags = append(tags, "ACP")
	}
	if c.SupportsHostLoopback {
		tags = append(tags, "loopback")
	}
	if c.SupportsPortForward {
		tags = append(tags, "ports")
	}
	if c.SupportsEgressPolicy {
		tags = append(tags, ui18n.T("plugins_cmd.cap.network"))
	}
	if c.SupportsBrowserImage {
		tags = append(tags, ui18n.T("plugins_cmd.cap.browser"))
	}
	if c.SupportsReconcile {
		tags = append(tags, ui18n.T("plugins_cmd.cap.reconcile"))
	}
	return tags
}

func agentCapabilityTags(c plugins.AgentCapabilities) []string {
	protos := make([]string, 0, len(c.SupportedProtocols))
	for _, p := range c.SupportedProtocols {
		protos = append(protos, string(p))
	}
	var tags []string
	if len(protos) > 0 {
		tags = append(tags, ui18n.Tf("plugins_cmd.cap.protocols", map[string]any{"Protocols": strings.Join(protos, "+")}))
	}
	if c.RequiresFullIsolation {
		tags = append(tags, "isolation=full")
	} else {
		tags = append(tags, "isolation=full+backend")
	}
	if c.SupportsACP {
		tags = append(tags, "ACP")
	}
	if c.SupportsRemoteMCP {
		tags = append(tags, ui18n.T("plugins_cmd.cap.remote_mcp"))
	}
	if c.SupportsBrowserMCP {
		tags = append(tags, ui18n.T("plugins_cmd.cap.browser_mcp"))
	}
	if c.SupportsStatusBar {
		tags = append(tags, ui18n.T("plugins_cmd.cap.status_bar"))
	}
	return tags
}

func providerCapabilityTags(c plugins.ProviderCapabilities) []string {
	var tags []string
	if c.MultiInstance {
		tags = append(tags, "multi-instance")
	}
	if c.FixedEndpoint {
		tags = append(tags, ui18n.T("plugins_cmd.cap.fixed_endpoint"))
	}
	if c.RequiresAPIKey {
		tags = append(tags, ui18n.T("plugins_cmd.cap.api_key"))
	} else {
		tags = append(tags, ui18n.T("plugins_cmd.cap.no_key"))
	}
	if c.RequiresHostLoop {
		tags = append(tags, ui18n.T("plugins_cmd.cap.host_loopback"))
	}
	return tags
}
