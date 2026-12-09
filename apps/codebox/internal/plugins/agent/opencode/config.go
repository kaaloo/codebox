package opencode

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/agent/internal/agentutil"
)

// ConfigConflict records a managed OpenCode field overridden by final-merge
// OPENCODE_CONFIG_CONTENT because the project config specifies another value.
type ConfigConflict struct {
	Field        string
	ProjectValue string
	ManagedValue string
}

// ComposeConfigContent renders the full, deterministic OPENCODE_CONFIG_CONTENT
// JSON document from the embedded baseline permissions/schema and the
// provider-agnostic AgentRenderInput IR. No raw secret ever enters the output.
func ComposeConfigContent(input plugin.AgentRenderInput) (string, error) {
	var base map[string]any
	if err := json.Unmarshal(baseConfigJSON, &base); err != nil {
		return "", fmt.Errorf("analyse de la configuration OpenCode embarquée : %w", err)
	}

	providers := buildProviderMap(input.Endpoints)
	if len(providers) == 0 {
		return "", errors.New("aucune plateforme d'inférence avec au moins un modèle à configurer pour OpenCode")
	}

	modelRef := strings.TrimSpace(input.SelectedModel)
	if modelRef == "" {
		modelRef = agentutil.DefaultModelFromEndpoints(input.Endpoints, nil)
	}
	if modelRef != "" {
		if parsed, err := plugin.ParseStrictModelRef(modelRef); err == nil {
			if _, exists := providers[parsed.InstanceID]; !exists {
				ids := make([]string, 0, len(providers))
				for id := range providers {
					ids = append(ids, id)
				}
				sort.Strings(ids)
				return "", fmt.Errorf("le modèle %q référence un fournisseur sans modèle configuré %q (fournisseurs configurés : %s)", modelRef, parsed.InstanceID, strings.Join(ids, ", "))
			}
		}
	}

	base["providers"] = providers
	if modelRef != "" {
		base["model"] = modelRef
	} else {
		delete(base, "model")
	}

	if mcp := buildMCPMap(input.MCPConnectors, input.BrowserMCPs); len(mcp) > 0 {
		base["mcp"] = mcp
	} else {
		delete(base, "mcp")
	}

	base["permissions"] = applyWebToolsPermissions(base["permissions"], input.AllowWebTools)
	base["policies"] = managedProviderPolicies(providers)

	out, err := json.Marshal(base)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func buildProviderMap(endpoints []plugin.InferenceEndpoint) map[string]any {
	providers := make(map[string]any, len(endpoints))
	for _, ep := range endpoints {
		inst := strings.TrimSpace(ep.InstanceID)
		baseURL := agentutil.EffectiveGuestBaseURL(ep)
		if inst == "" || baseURL == "" || len(ep.Models) == 0 {
			continue
		}
		models := make(map[string]any, len(ep.Models))
		for _, m := range ep.Models {
			id := m.EffectiveID()
			if id == "" {
				continue
			}
			name := strings.TrimSpace(m.Name)
			if name == "" {
				name = id
			}
			inputs := []string{"text"}
			if m.Capabilities.Vision {
				inputs = append(inputs, "image")
			}
			def := map[string]any{
				"name": name,
				"capabilities": map[string]any{
					"tools":  true,
					"input":  inputs,
					"output": []string{"text"},
				},
			}
			if apiID := strings.TrimSpace(m.APIModelID); apiID != "" {
				def["modelID"] = apiID
			}
			if m.Context > 0 && m.Output > 0 {
				def["limit"] = map[string]any{
					"context": m.Context,
					"output":  m.Output,
				}
			}
			if len(m.Capabilities.RequestParams) > 0 {
				def["body"] = m.Capabilities.RequestParams
			}
			models[id] = def
		}
		if len(models) == 0 {
			continue
		}
		settings := map[string]any{
			"baseURL": baseURL,
		}
		if ep.RequiresKey && strings.TrimSpace(ep.GuestAPIKeyEnv) != "" {
			settings["apiKey"] = "{env:" + strings.TrimSpace(ep.GuestAPIKeyEnv) + "}"
		}
		displayName := strings.TrimSpace(ep.DisplayName)
		if displayName == "" {
			displayName = inst
		}
		providers[inst] = map[string]any{
			"package":  "@ai-sdk/openai-compatible",
			"name":     displayName,
			"settings": settings,
			"models":   models,
		}
	}
	return providers
}

func buildMCPMap(remote []plugin.MCPConnector, browsers []plugin.BrowserMCP) map[string]any {
	entries := make(map[string]any, len(remote)+len(browsers))
	for _, c := range remote {
		name := strings.TrimSpace(c.Name)
		endpoint := strings.TrimSpace(c.Endpoint)
		if name == "" || endpoint == "" {
			continue
		}
		entries[name] = map[string]any{
			"type":    "remote",
			"url":     endpoint,
			"enabled": true,
		}
	}
	for _, b := range browsers {
		name := strings.TrimSpace(b.Name)
		cmd := strings.TrimSpace(b.Command)
		if name == "" || cmd == "" {
			continue
		}
		argv := append([]string{cmd}, b.Args...)
		entries[name] = map[string]any{
			"type":    "local",
			"command": argv,
			"enabled": true,
		}
	}
	return entries
}

func applyWebToolsPermissions(raw any, allow bool) any {
	effect := "deny"
	if allow {
		effect = "allow"
	}
	list, ok := raw.([]any)
	if !ok {
		return []any{
			map[string]any{"action": "webfetch", "resource": "*", "effect": effect},
			map[string]any{"action": "websearch", "resource": "*", "effect": effect},
		}
	}
	out := make([]any, 0, len(list)+2)
	sawFetch, sawSearch := false, false
	for _, item := range list {
		entry, ok := item.(map[string]any)
		if !ok {
			out = append(out, item)
			continue
		}
		cloned := make(map[string]any, len(entry))
		for k, v := range entry {
			cloned[k] = v
		}
		switch cloned["action"] {
		case "webfetch":
			cloned["effect"] = effect
			sawFetch = true
		case "websearch":
			cloned["effect"] = effect
			sawSearch = true
		}
		out = append(out, cloned)
	}
	if !sawFetch {
		out = append(out, map[string]any{"action": "webfetch", "resource": "*", "effect": effect})
	}
	if !sawSearch {
		out = append(out, map[string]any{"action": "websearch", "resource": "*", "effect": effect})
	}
	return out
}

func managedProviderPolicies(providers map[string]any) []map[string]any {
	ids := make([]string, 0, len(providers))
	for id := range providers {
		if strings.TrimSpace(id) != "" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	policies := make([]map[string]any, 0, len(ids)+2)
	policies = append(policies, map[string]any{
		"action":   "provider.use",
		"resource": "*",
		"effect":   "deny",
	})
	for _, id := range ids {
		policies = append(policies, map[string]any{
			"action":   "provider.use",
			"resource": id,
			"effect":   "allow",
		})
	}
	policies = append(policies, map[string]any{
		"action":   "integration.connect",
		"resource": "*",
		"effect":   "deny",
	})
	return policies
}

// DetectProjectConfigConflicts inspects the project's OpenCode config (if any,
// read-only and symlink-confined) and reports managed fields (`model`, curated
// `mcp.<name>`) that differ from the managed overlay.
func DetectProjectConfigConflicts(projectRoot string, input plugin.AgentRenderInput) ([]ConfigConflict, error) {
	rel := findProjectConfigRel(projectRoot)
	if rel == "" {
		return nil, nil
	}
	raw, err := agentutil.ReadConfinedRegularFile(projectRoot, rel, agentutil.DefaultMaxConfigBytes)
	if err != nil {
		return nil, fmt.Errorf("lecture de la configuration OpenCode du projet %s : %w", filepath.ToSlash(rel), err)
	}
	project, err := agentutil.ParseJSONC(raw)
	if err != nil {
		return nil, fmt.Errorf("analyse de la configuration OpenCode du projet %s : %w", filepath.ToSlash(rel), err)
	}

	var conflicts []ConfigConflict
	managedModel := strings.TrimSpace(input.SelectedModel)
	if managedModel == "" {
		managedModel = agentutil.DefaultModelFromEndpoints(input.Endpoints, nil)
	}
	if managedModel != "" {
		if rawModel, present := project["model"]; present {
			projectVal, ok := rawModel.(string)
			if !ok {
				encoded, _ := json.Marshal(rawModel)
				projectVal = string(encoded)
			}
			if projectVal != managedModel {
				conflicts = append(conflicts, ConfigConflict{
					Field:        "model",
					ProjectValue: projectVal,
					ManagedValue: managedModel,
				})
			}
		}
	}

	managedMCP := buildMCPMap(input.MCPConnectors, input.BrowserMCPs)
	if len(managedMCP) > 0 {
		projectMCP, _ := project["mcp"].(map[string]any)
		mergedProjectMCP := make(map[string]any, len(projectMCP))
		for k, v := range projectMCP {
			mergedProjectMCP[k] = v
		}
		if servers, ok := projectMCP["servers"].(map[string]any); ok {
			for k, v := range servers {
				mergedProjectMCP[k] = v
			}
		}
		for name, managed := range managedMCP {
			if projectVal, exists := mergedProjectMCP[name]; exists {
				pJSON, _ := json.Marshal(projectVal)
				mJSON, _ := json.Marshal(managed)
				if string(pJSON) != string(mJSON) {
					conflicts = append(conflicts, ConfigConflict{
						Field:        "mcp." + name,
						ProjectValue: string(pJSON),
						ManagedValue: string(mJSON),
					})
				}
			}
		}
	}

	sort.Slice(conflicts, func(i, j int) bool { return conflicts[i].Field < conflicts[j].Field })
	return conflicts, nil
}

// HasSessions parses `opencode session list --standalone --format json` output.
func HasSessions(output string) (bool, error) {
	if strings.TrimSpace(output) == "" {
		return false, nil
	}
	var sessions []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(output), &sessions); err != nil {
		return false, fmt.Errorf("analyse de la liste des sessions OpenCode : %w", err)
	}
	for _, s := range sessions {
		if !strings.HasPrefix(s.ID, "ses") {
			return false, errors.New("la liste des sessions OpenCode contient un identifiant de session invalide")
		}
	}
	return len(sessions) > 0, nil
}

// ResumeArgs decides whether to pass --continue to OpenCode TUI, returning
// warn=true when an existing session could not be safely resumed.
func ResumeArgs(hasSessions bool, sessionErr error, help string, helpErr error) (args []string, warn bool) {
	if sessionErr != nil {
		return nil, true
	}
	if !hasSessions {
		return nil, false
	}
	if helpErr != nil {
		return nil, true
	}
	if strings.Contains(help, "--continue") {
		return []string{"--continue"}, false
	}
	return nil, true
}
