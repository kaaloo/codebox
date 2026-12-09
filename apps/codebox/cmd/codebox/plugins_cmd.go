package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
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
			fmt.Println("Usage : codebox plugins [--json]")
			fmt.Println("Affiche les plugins compilés dans ce binaire, leurs capacités et les valeurs par défaut.")
			return 0, nil
		default:
			return 2, fmt.Errorf("option inconnue pour plugins : %s (attendu : --json)", a)
		}
	}
	inv, err := inv.EnsureRegistry()
	if err != nil {
		return 1, err
	}
	return writePluginsReport(os.Stdout, inv.Registry, jsonOut)
}

func buildPluginsReport(reg *plugin.Registry) PluginsReport {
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
		caps := []string{fmt.Sprintf("priorité=%d", st.Priority())}
		if st.Capabilities().Native {
			caps = append(caps, "trousseau natif")
		}
		if st.Capabilities().RequiresConsent {
			caps = append(caps, "consentement requis")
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
			caps = append(caps, "distant")
		} else {
			caps = append(caps, "local")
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

func writePluginsReport(w io.Writer, reg *plugin.Registry, jsonOut bool) (int, error) {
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
		{"Runtimes", report.Runtimes},
		{"Agents", report.Agents},
		{"Fournisseurs d'inférence", report.Providers},
		{"Trousseaux d'identifiants", report.CredentialStores},
		{"Sources de secrets de projet", report.SecretSources},
	}

	_, _ = fmt.Fprintf(w, "Plugins compilés (plateforme : %s)\n", report.GOOS)
	for _, sec := range sections {
		_, _ = fmt.Fprintf(w, "\n%s :\n", sec.title)
		if len(sec.items) == 0 {
			_, _ = fmt.Fprintln(w, "  (aucun)")
			continue
		}
		for _, item := range sec.items {
			var tags []string
			if item.Default {
				tags = append(tags, "défaut")
			}
			if !item.Supported {
				tags = append(tags, "non pris en charge sur "+report.GOOS)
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
				_, _ = fmt.Fprintf(w, "      capacités : %s\n", strings.Join(item.Capabilities, ", "))
			}
		}
	}
	return 0, nil
}

func runtimeCapabilityTags(c plugin.RuntimeCapabilities) []string {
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
		tags = append(tags, "réseau")
	}
	if c.SupportsBrowserImage {
		tags = append(tags, "navigateur")
	}
	if c.SupportsReconcile {
		tags = append(tags, "réconciliation")
	}
	return tags
}

func agentCapabilityTags(c plugin.AgentCapabilities) []string {
	protos := make([]string, 0, len(c.SupportedProtocols))
	for _, p := range c.SupportedProtocols {
		protos = append(protos, string(p))
	}
	var tags []string
	if len(protos) > 0 {
		tags = append(tags, "protocoles="+strings.Join(protos, "+"))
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
		tags = append(tags, "MCP distant")
	}
	if c.SupportsBrowserMCP {
		tags = append(tags, "MCP navigateur")
	}
	if c.SupportsStatusBar {
		tags = append(tags, "barre d'état")
	}
	return tags
}

func providerCapabilityTags(c plugin.ProviderCapabilities) []string {
	var tags []string
	if c.MultiInstance {
		tags = append(tags, "multi-instance")
	}
	if c.FixedEndpoint {
		tags = append(tags, "endpoint fixe")
	}
	if c.RequiresAPIKey {
		tags = append(tags, "clé API")
	} else {
		tags = append(tags, "sans clé")
	}
	if c.RequiresHostLoop {
		tags = append(tags, "loopback hôte")
	}
	return tags
}
