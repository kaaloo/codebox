package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"time"

	"charm.land/huh/v2"
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
	"github.com/etalab-ia/codebox/packages/plugins"
)

// wizardRegistryOrDefault returns reg when provided, or builds the default
// compiled-in plugin registry for callers that did not inject an explicit
// InvocationContext (such as legacy unit-test helpers).
func wizardRegistryOrDefault(reg *plugins.Registry) *plugins.Registry {
	if reg != nil {
		return reg
	}
	inv, err := newDefaultInvocation()
	if err != nil {
		return nil
	}
	return inv.Registry
}

func wizardRegistryFromContext(ctx context.Context) *plugins.Registry {
	if inv, ok := invocationFromContext(ctx); ok && inv.Registry != nil {
		return inv.Registry
	}
	return wizardRegistryOrDefault(nil)
}

func (o initOptions) registry() *plugins.Registry {
	if o.Invocation != nil && o.Invocation.Registry != nil {
		return o.Invocation.Registry
	}
	return wizardRegistryOrDefault(nil)
}

// wizardProviderOrder returns all OS-compatible inference provider plugins from
// reg in deterministic wizard order: the build default first, followed by the
// standard curated ordering for built-ins, then any additional/synthetic
// provider plugins sorted by ID.
func wizardProviderOrder(reg *plugins.Registry) []plugins.ProviderPlugin {
	reg = wizardRegistryOrDefault(reg)
	if reg == nil {
		return nil
	}
	providers := append([]plugins.ProviderPlugin(nil), reg.Providers()...)
	defaultID := strings.TrimSpace(reg.Defaults().Provider)
	rank := func(id string) int {
		if defaultID != "" && id == defaultID {
			return 0
		}
		switch id {
		case string(codebox.ProviderOpenAICompatible):
			return 1
		case string(codebox.ProviderMistral):
			return 2
		case string(codebox.ProviderLocal):
			return 3
		default:
			return 10
		}
	}
	sort.SliceStable(providers, func(i, j int) bool {
		ri, rj := rank(providers[i].Meta().ID), rank(providers[j].Meta().ID)
		if ri != rj {
			return ri < rj
		}
		return providers[i].Meta().ID < providers[j].Meta().ID
	})
	return providers
}

// wizardDefaultProviderID returns the preferred provider plugin ID from reg.
func wizardDefaultProviderID(reg *plugins.Registry) string {
	reg = wizardRegistryOrDefault(reg)
	if reg != nil {
		if p, err := reg.DefaultProvider(); err == nil {
			return p.Meta().ID
		}
		if list := wizardProviderOrder(reg); len(list) > 0 {
			return list[0].Meta().ID
		}
	}
	return string(codebox.ProviderOpenAICompatible)
}

// wizardProviderOptionLabel renders one provider plugin line in the setup
// multi-select, preserving curated built-in descriptions and live local-server
// detection while formatting any registered plugin from its PluginMeta.
func wizardProviderOptionLabel(p plugins.ProviderPlugin, detectedLocal []codebox.LocalServerCandidate) string {
	meta := p.Meta()
	switch meta.ID {
	case string(codebox.ProviderOpenAICompatible):
		return ui18n.T("wizplugin.provider.option.openai_compatible")
	case string(codebox.ProviderMistral):
		return ui18n.T("wizplugin.provider.option.mistral")
	case string(codebox.ProviderLocal):
		return formatSetupLocalPlatformLabel(detectedLocal)
	}
	name := strings.TrimSpace(meta.DisplayName)
	if name == "" {
		name = meta.ID
	}
	desc := strings.TrimSpace(meta.Description)
	if desc == "" {
		return name
	}
	return fmt.Sprintf("%-26s %s", name, desc)
}

// wizardProviderDisplayName resolves the short localized display label for kind
// from reg, falling back truthfully to kind when unregistered.
func wizardProviderDisplayName(reg *plugins.Registry, kind string) string {
	trimmed := strings.TrimSpace(kind)
	switch codebox.ProviderKind(trimmed) {
	case codebox.ProviderOpenAICompatible:
		return ui18n.T("wizplugin.provider.name.openai_compatible")
	case codebox.ProviderMistral:
		return ui18n.T("wizplugin.provider.name.mistral")
	case codebox.ProviderLocal:
		return ui18n.T("wizplugin.provider.name.local")
	}
	reg = wizardRegistryOrDefault(reg)
	if reg != nil {
		if p, err := reg.Provider(trimmed); err == nil {
			if name := strings.TrimSpace(p.Meta().DisplayName); name != "" {
				return name
			}
		}
	}
	return trimmed
}

func wizardProviderRequiresHostLoopback(reg *plugins.Registry, kind string) bool {
	reg = wizardRegistryOrDefault(reg)
	if reg != nil {
		if p, err := reg.Provider(strings.TrimSpace(kind)); err == nil {
			return p.Capabilities().RequiresHostLoop
		}
	}
	return codebox.ProviderKind(strings.TrimSpace(kind)) == codebox.ProviderLocal
}

func wizardProviderNonSecretFields(p plugins.ProviderPlugin) []plugins.FieldSpec {
	if p == nil {
		return nil
	}
	var out []plugins.FieldSpec
	for _, f := range p.ConfigFields() {
		if f.Kind == plugins.FieldSecret || f.Advanced {
			continue
		}
		out = append(out, f)
	}
	return out
}

func wizardProviderSecretField(p plugins.ProviderPlugin) (plugins.FieldSpec, bool) {
	if p == nil {
		return plugins.FieldSpec{}, false
	}
	for _, f := range p.ConfigFields() {
		if f.Kind == plugins.FieldSecret {
			return f, true
		}
	}
	return plugins.FieldSpec{}, false
}

// isDefaultFunc reports whether fn still points to def (i.e., was not stubbed
// by a test seam). This lets registry-aware callers pass their injected
// plugin.Registry without breaking tests that override package-level func vars.
func isDefaultFunc(fn, def any) bool {
	if fn == nil || def == nil {
		return false
	}
	return reflect.ValueOf(fn).Pointer() == reflect.ValueOf(def).Pointer()
}

// wizardPlatformNeedsConfig reports whether a custom ProviderPlugin still
// needs interactive collection of its declared non-secret ConfigFields.
func wizardPlatformNeedsConfig(p plugins.ProviderPlugin, cur codebox.SetupPlatform) bool {
	fields := wizardProviderNonSecretFields(p)
	if len(fields) == 0 {
		return false
	}
	existing := map[string]any{}
	if len(cur.Config) > 0 {
		_ = json.Unmarshal(cur.Config, &existing)
	}
	if strings.TrimSpace(cur.Name) != "" {
		existing["name"] = strings.TrimSpace(cur.Name)
	}
	if strings.TrimSpace(cur.BaseURL) != "" {
		existing["baseURL"] = strings.TrimSpace(cur.BaseURL)
	}
	if len(existing) == 0 {
		return true
	}
	for _, f := range fields {
		if f.Required {
			val, ok := existing[f.Key]
			if !ok {
				return true
			}
			if s, isStr := val.(string); isStr && strings.TrimSpace(s) == "" {
				return true
			}
		}
	}
	_, err := p.Resolve(plugins.ProviderInstanceConfig{
		ID:            cur.ID,
		Kind:          cur.Kind,
		Name:          cur.Name,
		BaseURL:       cur.BaseURL,
		CredentialRef: cur.CredentialRef,
		Config:        cur.Config,
	})
	return err != nil
}

// mergePluginConfig merges newly prompted values onto existingConfig while
// dropping any FieldSecret keys declared by fields, so unprompted advanced or
// extra settings survive reconfiguration without ever persisting secrets.
func mergePluginConfig(existingConfig, prompted map[string]any, fields []plugins.FieldSpec) (json.RawMessage, error) {
	secretKeys := make(map[string]bool)
	for _, f := range fields {
		if f.Kind == plugins.FieldSecret {
			secretKeys[f.Key] = true
		}
	}
	merged := make(map[string]any, len(existingConfig)+len(prompted))
	for k, v := range existingConfig {
		if !secretKeys[k] {
			merged[k] = v
		}
	}
	for k, v := range prompted {
		if !secretKeys[k] {
			merged[k] = v
		}
	}
	if len(merged) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

// promptSetupPluginConfig collects non-secret FieldSpecs declared by a
// ProviderPlugin via PromptPluginFields, merges them onto existing unprompted
// non-secret settings, and validates the resulting instance through
// ProviderPlugin.Resolve. Secrets are never collected here.
func promptSetupPluginConfig(ctx context.Context, p plugins.ProviderPlugin, in *bufio.Reader, current codebox.SetupPlatform) (codebox.SetupPlatform, error) {
	fields := wizardProviderNonSecretFields(p)
	if len(fields) == 0 {
		return current, nil
	}
	existingConfig := map[string]any{}
	if len(current.Config) > 0 {
		_ = json.Unmarshal(current.Config, &existingConfig)
	}
	promptExisting := make(map[string]any, len(existingConfig)+2)
	for k, v := range existingConfig {
		promptExisting[k] = v
	}
	if strings.TrimSpace(current.Name) != "" {
		promptExisting["name"] = strings.TrimSpace(current.Name)
	}
	if strings.TrimSpace(current.BaseURL) != "" {
		promptExisting["baseURL"] = strings.TrimSpace(current.BaseURL)
	}
	res, err := PromptPluginFields(ctx, p.Meta(), fields, FieldPromptOptions{
		Existing: promptExisting,
		Reader:   in,
	})
	if err != nil {
		if errors.Is(err, huh.ErrUserAborted) {
			return current, errSetupCancelled
		}
		return current, err
	}
	updated := current
	if v, ok := res.Config["name"].(string); ok && strings.TrimSpace(v) != "" {
		updated.Name = strings.TrimSpace(v)
		delete(res.Config, "name")
		delete(existingConfig, "name")
	}
	if v, ok := res.Config["baseURL"].(string); ok && strings.TrimSpace(v) != "" {
		nextBase := strings.TrimSpace(v)
		if nextBase != strings.TrimSpace(current.BaseURL) {
			updated.CredentialRef = ""
		}
		updated.BaseURL = nextBase
		delete(res.Config, "baseURL")
		delete(existingConfig, "baseURL")
	}
	mergedCfg, cerr := mergePluginConfig(existingConfig, res.Config, p.ConfigFields())
	if cerr != nil {
		return current, cerr
	}
	updated.Config = mergedCfg
	ep, err := p.Resolve(plugins.ProviderInstanceConfig{
		ID:            updated.ID,
		Kind:          updated.Kind,
		Name:          updated.Name,
		BaseURL:       updated.BaseURL,
		CredentialRef: updated.CredentialRef,
		Config:        updated.Config,
	})
	if err != nil {
		return current, err
	}
	if ep.InstanceID != "" {
		updated.ID = ep.InstanceID
	}
	if ep.DisplayName != "" {
		updated.Name = ep.DisplayName
	}
	if ep.HostBaseURL != "" {
		updated.BaseURL = ep.HostBaseURL
	}
	if ep.CredentialRef != "" {
		updated.CredentialRef = ep.CredentialRef
	}
	return updated, nil
}

func isBuiltinProviderKind(kind string) bool {
	switch codebox.ProviderKind(strings.TrimSpace(kind)) {
	case codebox.ProviderOpenAICompatible, codebox.ProviderMistral, codebox.ProviderLocal:
		return true
	default:
		return false
	}
}

func providerInstanceConfigsFromSettings(settings []codebox.ProviderSettings) []plugins.ProviderInstanceConfig {
	cfgs := make([]plugins.ProviderInstanceConfig, 0, len(settings))
	for _, s := range settings {
		cfg := plugins.ProviderInstanceConfig{
			ID:            strings.TrimSpace(s.ID),
			Kind:          strings.TrimSpace(string(s.Kind)),
			Name:          strings.TrimSpace(s.Name),
			BaseURL:       strings.TrimSpace(s.BaseURL),
			CredentialRef: strings.TrimSpace(s.CredentialRef),
			Config:        append(json.RawMessage(nil), s.Config...),
		}
		if cfg.Kind == string(codebox.ProviderOpenAICompatible) {
			if cfg.Name == "" {
				cfg.Name = codebox.DefaultOpenAICompatibleName
			}
			if cfg.BaseURL == "" {
				cfg.BaseURL = codebox.DefaultOpenAICompatibleBaseURL
			}
		}
		cfgs = append(cfgs, cfg)
	}
	return cfgs
}

// resolveWizardProviders resolves provider settings through reg's registered
// ProviderPlugins (enforcing core's host-disjointness, env-uniqueness, and
// host-bound credentialRef invariants) so both built-in and third-party
// synthetic provider plugins work end-to-end across setup and init.
func resolveWizardProviders(reg *plugins.Registry, settings []codebox.ProviderSettings) ([]codebox.InferenceProvider, error) {
	reg = wizardRegistryOrDefault(reg)
	if reg == nil {
		return codebox.ResolveProviders(settings)
	}
	if len(settings) == 0 {
		if defID := wizardDefaultProviderID(reg); defID == string(codebox.ProviderOpenAICompatible) {
			settings = codebox.DefaultProviderSettings()
		} else {
			settings = []codebox.ProviderSettings{{Kind: codebox.ProviderKind(defID)}}
		}
	}
	cfgs := providerInstanceConfigsFromSettings(settings)
	endpoints, err := core.ResolveProviderEndpoints(reg, nil, cfgs)
	if err != nil {
		return nil, err
	}
	out := make([]codebox.InferenceProvider, 0, len(endpoints))
	for i, ep := range endpoints {
		host := ""
		if len(ep.AllowHosts) > 0 {
			host = ep.AllowHosts[0]
		} else if ep.Kind == string(codebox.ProviderLocal) {
			host = codebox.LocalModelHost
		} else if u, perr := url.Parse(ep.HostBaseURL); perr == nil {
			host = strings.ToLower(u.Hostname())
		}
		catalogueURL := ""
		if ep.HostBaseURL != "" && isBuiltinProviderKind(ep.Kind) {
			catalogueURL = strings.TrimRight(ep.HostBaseURL, "/") + "/models"
		}
		var credKind codebox.CredentialKind
		if ep.RequiresKey {
			credKind = codebox.CredentialKind(ep.Kind)
		}
		out = append(out, codebox.InferenceProvider{
			ID:             ep.InstanceID,
			Kind:           codebox.ProviderKind(ep.Kind),
			Name:           ep.DisplayName,
			BaseURL:        ep.HostBaseURL,
			CatalogueURL:   catalogueURL,
			CredentialKind: credKind,
			CredentialRef:  ep.CredentialRef,
			APIKeyEnv:      ep.GuestAPIKeyEnv,
			Host:           host,
			LocalPort:      ep.LocalPort,
			NoKey:          !ep.RequiresKey,
			Config:         append(json.RawMessage(nil), cfgs[i].Config...),
		})
	}
	return out, nil
}

// fetchWizardProviderCatalogue loads the selectable models for provider. Test
// overrides of setupProviderCatalogueFn take precedence; otherwise it delegates
// to fetchWizardProviderCatalogueCore.
func fetchWizardProviderCatalogue(ctx context.Context, reg *plugins.Registry, provider codebox.InferenceProvider) ([]codebox.CatalogueModel, error) {
	if !isDefaultFunc(setupProviderCatalogueFn, defaultSetupProviderCatalogue) {
		return setupProviderCatalogueFn(provider)
	}
	return fetchWizardProviderCatalogueCore(ctx, reg, provider)
}

// fetchWizardProviderCatalogueCore resolves models for built-in providers via
// their established HTTP/localhost loaders, and routes any custom
// ProviderPlugin (keyed or keyless) through ProviderPlugin.ListModels.
func fetchWizardProviderCatalogueCore(ctx context.Context, reg *plugins.Registry, provider codebox.InferenceProvider) ([]codebox.CatalogueModel, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if provider.Kind == codebox.ProviderLocal {
		probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		ids, err := probeLocalModelServerFn(probeCtx, provider.BaseURL)
		if err != nil {
			return nil, err
		}
		models := make([]codebox.CatalogueModel, 0, len(ids))
		for _, id := range ids {
			models = append(models, codebox.CatalogueModel{ID: id, Type: "text-generation"})
		}
		return models, nil
	}
	if !isBuiltinProviderKind(string(provider.Kind)) {
		if reg == nil {
			reg = wizardRegistryFromContext(ctx)
		}
		if reg != nil {
			if p, err := reg.Provider(string(provider.Kind)); err == nil {
				ep, rerr := p.Resolve(plugins.ProviderInstanceConfig{
					ID:            provider.InstanceID(),
					Kind:          string(provider.Kind),
					Name:          provider.Name,
					BaseURL:       provider.BaseURL,
					CredentialRef: provider.CredentialRef,
					Config:        append(json.RawMessage(nil), provider.Config...),
				})
				if rerr != nil {
					return nil, rerr
				}
				var apiKey string
				if ep.RequiresKey && !provider.NoKey {
					key, kerr := resolveModelsProviderKey(ctx, provider)
					if kerr != nil {
						return nil, kerr
					}
					apiKey = key
				}
				specs, lerr := p.ListModels(ctx, ep, apiKey, nil, nil)
				if lerr != nil {
					return nil, lerr
				}
				sort.SliceStable(specs, func(i, j int) bool {
					return specs[i].Default && !specs[j].Default
				})
				models := make([]codebox.CatalogueModel, 0, len(specs))
				seen := make(map[string]bool, len(specs))
				for _, spec := range specs {
					id := spec.EffectiveID()
					if id == "" || seen[id] {
						continue
					}
					seen[id] = true
					models = append(models, codebox.CatalogueModel{
						ID:   id,
						Type: "text-generation",
					})
				}
				return models, nil
			}
		}
	}
	apiKey, err := resolveModelsProviderKey(ctx, provider)
	if err != nil {
		return nil, err
	}
	return codebox.FetchProviderModels(ctx, nil, provider, apiKey)
}

// validateWizardProjectProviders validates project provider settings against
// host-approved user settings through core.ValidateProjectProviders so both
// built-in and custom ProviderPlugins enforce host-bound credentials and local
// loopback approval.
func validateWizardProjectProviders(reg *plugins.Registry, projectSettings, userSettings []codebox.ProviderSettings) error {
	if len(projectSettings) == 0 {
		return nil
	}
	reg = wizardRegistryOrDefault(reg)
	if reg == nil {
		return codebox.ValidateProjectProviders(projectSettings, userSettings)
	}
	effectiveUser := userSettings
	if len(effectiveUser) == 0 {
		if defID := wizardDefaultProviderID(reg); defID == string(codebox.ProviderOpenAICompatible) {
			effectiveUser = codebox.DefaultProviderSettings()
		} else {
			effectiveUser = []codebox.ProviderSettings{{Kind: codebox.ProviderKind(defID)}}
		}
	}
	return core.ValidateProjectProviders(
		reg,
		providerInstanceConfigsFromSettings(projectSettings),
		providerInstanceConfigsFromSettings(effectiveUser),
	)
}

// validateWizardProviderKey probes key against provider using the owning
// ProviderPlugin for custom plugins, while preserving codebox.ValidateProviderKey
// for the built-in providers.
func validateWizardProviderKey(ctx context.Context, reg *plugins.Registry, provider codebox.InferenceProvider, key string) codebox.CredentialProbe {
	switch provider.Kind {
	case codebox.ProviderOpenAICompatible, codebox.ProviderMistral, codebox.ProviderLocal:
		return codebox.ValidateProviderKey(ctx, nil, provider, key)
	}
	reg = wizardRegistryOrDefault(reg)
	if reg != nil {
		if p, err := reg.Provider(string(provider.Kind)); err == nil {
			ep, rerr := p.Resolve(plugins.ProviderInstanceConfig{
				ID:            provider.InstanceID(),
				Kind:          string(provider.Kind),
				Name:          provider.Name,
				BaseURL:       provider.BaseURL,
				CredentialRef: provider.CredentialRef,
				Config:        append(json.RawMessage(nil), provider.Config...),
			})
			if rerr != nil {
				return codebox.CredentialProbe{Unreachable: true, Detail: rerr.Error()}
			}
			if verr := p.VerifyCredential(ctx, ep, key, nil); verr != nil {
				var rejected codebox.RejectedCredentialError
				if errors.As(verr, &rejected) {
					return codebox.CredentialProbe{Rejected: true, Detail: rejected.Detail}
				}
				return codebox.CredentialProbe{Unreachable: true, Detail: verr.Error()}
			}
			return codebox.CredentialProbe{}
		}
	}
	return codebox.ValidateProviderKey(ctx, nil, provider, key)
}

// providerKeyScreenHeaderWithRegistry renders the [1/3] key-entry screen from
// the owning ProviderPlugin's metadata, capabilities, and secret FieldSpec.
func providerKeyScreenHeaderWithRegistry(reg *plugins.Registry, provider codebox.InferenceProvider, fallback bool) string {
	switch provider.Kind {
	case codebox.ProviderMistral:
		return ui18n.Tf("wizplugin.key_header.mistral", map[string]any{"StoreLine": providerStoreLine(fallback)})
	case codebox.ProviderOpenAICompatible:
		return ui18n.Tf("wizplugin.key_header.openai_compatible", map[string]any{
			"Name":      provider.Name,
			"BaseURL":   provider.BaseURL,
			"StoreLine": providerStoreLine(fallback),
		})
	}
	reg = wizardRegistryOrDefault(reg)
	var b strings.Builder
	displayName := strings.TrimSpace(provider.Name)
	var p plugins.ProviderPlugin
	if reg != nil {
		if found, err := reg.Provider(string(provider.Kind)); err == nil {
			p = found
			if displayName == "" {
				displayName = strings.TrimSpace(found.Meta().DisplayName)
			}
		}
	}
	if displayName == "" {
		displayName = string(provider.Kind)
	}
	fmt.Fprintf(&b, "%s\n\n", ui18n.Tf("wizplugin.key_header.custom_title", map[string]any{"Name": displayName}))
	if p != nil {
		if desc := strings.TrimSpace(p.Meta().Description); desc != "" {
			fmt.Fprintf(&b, "%s\n", desc)
		}
		if !p.Capabilities().FixedEndpoint && strings.TrimSpace(provider.BaseURL) != "" {
			fmt.Fprintf(&b, "%s\n", ui18n.Tf("wizplugin.key_header.base_url", map[string]any{"BaseURL": provider.BaseURL}))
		}
		if secretField, ok := wizardProviderSecretField(p); ok && strings.TrimSpace(secretField.Description) != "" {
			fmt.Fprintf(&b, "%s\n", strings.TrimSpace(secretField.Description))
		}
		if notice := strings.TrimSpace(p.Meta().TrustNotice); notice != "" {
			fmt.Fprintf(&b, "%s\n", notice)
		}
	}
	fmt.Fprintf(&b, "%s\n", providerStoreLine(fallback))
	return b.String()
}

// wizardAgentOrder lists OS-compatible AgentPlugins from reg in deterministic
// wizard order: build default first, then Pi when present, then any remaining
// agents sorted by ID.
func wizardAgentOrder(reg *plugins.Registry) []plugins.AgentPlugin {
	reg = wizardRegistryOrDefault(reg)
	if reg == nil {
		return nil
	}
	agents := append([]plugins.AgentPlugin(nil), reg.Agents()...)
	defaultID := strings.TrimSpace(reg.Defaults().Agent)
	rank := func(id string) int {
		if defaultID != "" && id == defaultID {
			return 0
		}
		switch id {
		case string(codebox.HarnessOpenCode):
			return 1
		case string(codebox.HarnessPi):
			return 2
		default:
			return 10
		}
	}
	sort.SliceStable(agents, func(i, j int) bool {
		ri, rj := rank(agents[i].Meta().ID), rank(agents[j].Meta().ID)
		if ri != rj {
			return ri < rj
		}
		return agents[i].Meta().ID < agents[j].Meta().ID
	})
	return agents
}

func wizardDefaultAgentID(reg *plugins.Registry) string {
	reg = wizardRegistryOrDefault(reg)
	if reg != nil {
		if ag, err := reg.DefaultAgent(); err == nil {
			return ag.Meta().ID
		}
		if list := wizardAgentOrder(reg); len(list) > 0 {
			return list[0].Meta().ID
		}
	}
	return string(codebox.DefaultHarness)
}

func wizardAgentOptions(reg *plugins.Registry) []huh.Option[string] {
	agents := wizardAgentOrder(reg)
	defaultID := wizardDefaultAgentID(reg)
	options := make([]huh.Option[string], 0, len(agents))
	for _, ag := range agents {
		meta := ag.Meta()
		label := strings.TrimSpace(meta.DisplayName)
		if label == "" {
			label = meta.ID
		}
		switch meta.ID {
		case string(codebox.HarnessOpenCode):
			if meta.ID == defaultID {
				label = ui18n.T("wizplugin.agent.opencode_recommended")
			}
		case string(codebox.HarnessPi):
			label = "Pi"
		default:
			if meta.ID == defaultID {
				label = ui18n.Tf("wizplugin.recommended_suffix", map[string]any{"Label": label})
			}
			if desc := strings.TrimSpace(meta.Description); desc != "" {
				label += " — " + desc
			}
		}
		options = append(options, huh.NewOption(label, meta.ID))
	}
	return options
}

func wizardAgentDisplayName(reg *plugins.Registry, id string) string {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		trimmed = wizardDefaultAgentID(reg)
	}
	reg = wizardRegistryOrDefault(reg)
	if reg != nil {
		if ag, err := reg.Agent(trimmed); err == nil {
			if name := strings.TrimSpace(ag.Meta().DisplayName); name != "" {
				return name
			}
		}
	}
	switch codebox.Harness(trimmed) {
	case codebox.HarnessPi:
		return "Pi"
	case codebox.HarnessOpenCode, "":
		return "OpenCode"
	default:
		return trimmed
	}
}

func wizardValidateAgentID(reg *plugins.Registry, raw string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return wizardDefaultAgentID(reg), nil
	}
	reg = wizardRegistryOrDefault(reg)
	if reg != nil {
		ag, err := reg.Agent(trimmed)
		if err == nil {
			return ag.Meta().ID, nil
		}
		agents := wizardAgentOrder(reg)
		ids := make([]string, 0, len(agents))
		for _, a := range agents {
			ids = append(ids, a.Meta().ID)
		}
		return "", errors.New(ui18n.Tf("wizplugin.err.unknown_agent", map[string]any{"Agent": raw, "Choices": strings.Join(ids, ", ")}))
	}
	resolved, err := codebox.ResolveHarness(trimmed)
	if err != nil {
		return "", err
	}
	return string(resolved), nil
}

func wizardAgentRequiresReliableToolStream(reg *plugins.Registry, id string) bool {
	reg = wizardRegistryOrDefault(reg)
	if reg != nil {
		if ag, err := reg.ResolveAgent(strings.TrimSpace(id)); err == nil {
			return ag.Capabilities().RequiresReliableToolStream
		}
	}
	return codebox.Harness(strings.TrimSpace(id)) == codebox.HarnessPi
}

// wizardValidateIsolationChoice checks whether value is compatible with the
// chosen agent and runtime capabilities in reg.
func wizardValidateIsolationChoice(reg *plugins.Registry, value string, answers codebox.InitAnswers) error {
	iso, err := codebox.ResolveIsolation(value, "")
	if err != nil {
		return err
	}
	reg = wizardRegistryOrDefault(reg)
	agentID := effectiveInitHarnessWithRegistry(reg, answers)
	if reg != nil {
		ag, aerr := reg.ResolveAgent(agentID)
		if aerr == nil {
			if iso == codebox.IsolationBackend && ag.Capabilities().RequiresFullIsolation {
				if ag.Meta().ID == string(codebox.HarnessPi) {
					return errors.New(ui18n.T("wizplugin.err.pi_requires_full_isolation"))
				}
				return errors.New(ui18n.Tf("wizplugin.err.agent_requires_full_isolation", map[string]any{"Agent": ag.Meta().DisplayName}))
			}
			rtID := string(effectiveInitRuntimeWithRegistry(reg, answers))
			if rt, rerr := reg.ResolveRuntime(rtID); rerr == nil {
				if cerr := plugins.ValidateCompatibility(plugins.CompatibilityRequest{
					Runtime:   rt,
					Agent:     ag,
					Isolation: plugins.Isolation(iso),
				}); cerr != nil {
					return cerr
				}
			}
			return nil
		}
	}
	if codebox.HarnessRequiresFullIsolation(initHarnessValue(answers)) && iso == codebox.IsolationBackend {
		return errors.New(ui18n.T("wizplugin.err.pi_requires_full_isolation"))
	}
	return nil
}

// wizardRuntimeOrderForOS lists RuntimePlugins from reg that support goos in
// deterministic wizard order: build default first, agent-vm second, then any
// additional/synthetic runtime plugins sorted by ID.
func wizardRuntimeOrderForOS(reg *plugins.Registry, goos string) []plugins.RuntimePlugin {
	reg = wizardRegistryOrDefault(reg)
	if reg == nil {
		return nil
	}
	if goos == "" {
		goos = runtime.GOOS
	}
	all := reg.AllRuntimes()
	filtered := make([]plugins.RuntimePlugin, 0, len(all))
	for _, rt := range all {
		if rt.Meta().SupportsPlatform(goos) {
			filtered = append(filtered, rt)
		}
	}
	defaultID := strings.TrimSpace(reg.Defaults().Runtime)
	rank := func(id string) int {
		if defaultID != "" && id == defaultID {
			return 0
		}
		switch id {
		case string(codebox.RuntimeMicrosandbox):
			return 1
		case string(codebox.RuntimeAgentVM):
			return 2
		default:
			return 10
		}
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		ri, rj := rank(filtered[i].Meta().ID), rank(filtered[j].Meta().ID)
		if ri != rj {
			return ri < rj
		}
		return filtered[i].Meta().ID < filtered[j].Meta().ID
	})
	return filtered
}

func wizardDefaultRuntime(reg *plugins.Registry) codebox.Runtime {
	reg = wizardRegistryOrDefault(reg)
	if reg != nil {
		if rt, err := reg.DefaultRuntime(); err == nil {
			return codebox.Runtime(rt.Meta().ID)
		}
		if list := wizardRuntimeOrderForOS(reg, reg.GOOS()); len(list) > 0 {
			return codebox.Runtime(list[0].Meta().ID)
		}
	}
	return codebox.RuntimeMicrosandbox
}

func wizardRuntimeOptionsForOS(reg *plugins.Registry, goos string) []huh.Option[string] {
	rts := wizardRuntimeOrderForOS(reg, goos)
	defaultID := string(wizardDefaultRuntime(reg))
	options := make([]huh.Option[string], 0, len(rts))
	for _, rt := range rts {
		meta := rt.Meta()
		label := strings.TrimSpace(meta.DisplayName)
		if label == "" {
			label = meta.ID
		}
		switch meta.ID {
		case string(codebox.RuntimeMicrosandbox):
			if meta.ID == defaultID {
				label = ui18n.T("wizplugin.runtime.microsandbox_recommended")
			}
		case string(codebox.RuntimeAgentVM):
			label = ui18n.T("wizplugin.runtime.agentvm_experimental")
		default:
			if meta.ID == defaultID {
				label = ui18n.Tf("wizplugin.recommended_suffix", map[string]any{"Label": label})
			}
			if desc := strings.TrimSpace(meta.Description); desc != "" {
				label = ui18n.Tf("wizplugin.runtime.option_with_desc", map[string]any{"Label": label, "Description": desc})
			}
		}
		options = append(options, huh.NewOption(label, meta.ID))
	}
	return options
}

func wizardRuntimeDisplayName(reg *plugins.Registry, rt codebox.Runtime) string {
	trimmed := strings.TrimSpace(string(rt))
	if trimmed == "" {
		trimmed = string(wizardDefaultRuntime(reg))
	}
	switch codebox.Runtime(trimmed) {
	case codebox.RuntimeMicrosandbox:
		return "Microsandbox"
	case codebox.RuntimeAgentVM:
		return "agent-vm"
	}
	reg = wizardRegistryOrDefault(reg)
	if reg != nil {
		if p, err := reg.Runtime(trimmed); err == nil {
			if name := strings.TrimSpace(p.Meta().DisplayName); name != "" {
				return name
			}
		}
	}
	return trimmed
}

func wizardValidateRuntimeID(reg *plugins.Registry, raw string) (codebox.Runtime, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "--microsandbox" || trimmed == "--agent-vm" {
		target := strings.TrimPrefix(trimmed, "--")
		return "", errors.New(ui18n.Tf("wizplugin.err.removed_runtime_flag", map[string]any{"Flag": trimmed, "Target": target}))
	}
	if trimmed == "" {
		return wizardDefaultRuntime(reg), nil
	}
	reg = wizardRegistryOrDefault(reg)
	if reg != nil {
		if rt, err := reg.Runtime(trimmed); err == nil {
			return codebox.Runtime(rt.Meta().ID), nil
		}
		for _, rt := range reg.AllRuntimes() {
			if rt.Meta().ID == trimmed {
				return "", errors.New(ui18n.Tf("wizplugin.err.runtime_unsupported_os", map[string]any{
					"Runtime":   rt.Meta().DisplayName,
					"GOOS":      reg.GOOS(),
					"Platforms": strings.Join(rt.Meta().Platforms, "/"),
				}))
			}
		}
		if trimmed == string(codebox.RuntimeAgentVM) && reg.GOOS() == "windows" {
			return "", errors.New(ui18n.Tf("wizplugin.err.agentvm_macos_linux_only", map[string]any{"Default": wizardDefaultRuntime(reg)}))
		}
		available := wizardRuntimeOrderForOS(reg, reg.GOOS())
		ids := make([]string, 0, len(available))
		for _, rt := range available {
			ids = append(ids, rt.Meta().ID)
		}
		return "", errors.New(ui18n.Tf("wizplugin.err.unknown_runtime", map[string]any{
			"Runtime": trimmed,
			"Choices": strings.Join(ids, ", "),
			"Default": wizardDefaultRuntime(reg),
		}))
	}
	return codebox.ResolveRuntime(trimmed, "")
}

// wizardRuntimeNotice returns the trust notice (mounted workspace or custom
// TrustNotice) and missing-prerequisite hint for rt from reg.
func wizardRuntimeNotice(ctx context.Context, reg *plugins.Registry, rt codebox.Runtime) string {
	reg = wizardRegistryOrDefault(reg)
	var lines []string
	var p plugins.RuntimePlugin
	if reg != nil {
		if found, err := reg.Runtime(string(rt)); err == nil {
			p = found
		}
	}
	if p != nil {
		if p.Capabilities().WorkspaceMode == plugins.WorkspaceMounted {
			if p.Meta().ID == string(codebox.RuntimeAgentVM) {
				lines = append(lines, ui18n.T("wizplugin.runtime.mounted_warning"))
			} else if notice := strings.TrimSpace(p.Meta().TrustNotice); notice != "" {
				lines = append(lines, notice)
			} else {
				lines = append(lines, ui18n.T("wizplugin.runtime.mounted_warning"))
			}
		} else if notice := strings.TrimSpace(p.Meta().TrustNotice); notice != "" {
			lines = append(lines, notice)
		}
	} else if rt == codebox.RuntimeAgentVM {
		lines = append(lines, ui18n.T("wizplugin.runtime.mounted_warning"))
	}

	var installed bool
	var hint string
	if p != nil && rt != codebox.RuntimeMicrosandbox && rt != codebox.RuntimeAgentVM {
		if ctx == nil {
			ctx = context.Background()
		}
		installed, hint = p.CheckInstalled(ctx)
	} else {
		installed, hint = runtimeInstallHintFn(rt)
	}
	if !installed && strings.TrimSpace(hint) != "" {
		lines = append(lines, ui18n.Tf("wizplugin.runtime.not_installed", map[string]any{"Runtime": rt, "Hint": strings.TrimSpace(hint)}))
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func wizardRuntimeSupportsHostLoopback(reg *plugins.Registry, rt codebox.Runtime) bool {
	reg = wizardRegistryOrDefault(reg)
	if reg != nil {
		if p, err := reg.ResolveRuntime(string(rt)); err == nil {
			return p.Capabilities().SupportsHostLoopback
		}
	}
	return rt == "" || rt == codebox.RuntimeMicrosandbox
}

func wizardRuntimeSupportsGitHubWorkflow(reg *plugins.Registry, rt codebox.Runtime) bool {
	reg = wizardRegistryOrDefault(reg)
	if reg != nil {
		if p, err := reg.ResolveRuntime(string(rt)); err == nil {
			caps := p.Capabilities()
			return caps.WorkspaceMode == plugins.WorkspaceSealed && caps.SecretTransport == plugins.SecretTransportProxy
		}
	}
	return rt == "" || rt == codebox.RuntimeMicrosandbox
}

func effectiveInitRuntimeWithRegistry(reg *plugins.Registry, answers codebox.InitAnswers) codebox.Runtime {
	if answers.Runtime == "" {
		return wizardDefaultRuntime(reg)
	}
	return answers.Runtime
}

func effectiveInitHarnessWithRegistry(reg *plugins.Registry, answers codebox.InitAnswers) string {
	if strings.TrimSpace(answers.Harness) == "" {
		return wizardDefaultAgentID(reg)
	}
	return strings.TrimSpace(answers.Harness)
}

// promptInitPluginConfigFields collects non-secret, non-advanced ConfigFields
// for a custom (non-builtin) RuntimePlugin or AgentPlugin during `codebox init`,
// preserving any unprompted non-secret settings (such as advanced keys) already
// present in existingRaw.
func promptInitPluginConfigFields(ctx context.Context, meta plugins.PluginMeta, fields []plugins.FieldSpec, existingRaw json.RawMessage, in *bufio.Reader) (json.RawMessage, error) {
	var promptable []plugins.FieldSpec
	for _, f := range fields {
		if f.Advanced || f.Kind == plugins.FieldSecret {
			continue
		}
		promptable = append(promptable, f)
	}
	if len(promptable) == 0 {
		return existingRaw, nil
	}
	existing := map[string]any{}
	if len(existingRaw) > 0 {
		_ = json.Unmarshal(existingRaw, &existing)
	}
	res, err := PromptPluginFields(ctx, meta, promptable, FieldPromptOptions{
		Existing: existing,
		Reader:   in,
	})
	if err != nil {
		return existingRaw, err
	}
	return mergePluginConfig(existing, res.Config, fields)
}

func isBuiltinRuntimeID(id string) bool {
	return id == string(codebox.RuntimeMicrosandbox) || id == string(codebox.RuntimeAgentVM)
}

func isBuiltinAgentID(id string) bool {
	return id == string(codebox.HarnessOpenCode) || id == string(codebox.HarnessPi)
}
