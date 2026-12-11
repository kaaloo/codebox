package plugins

import (
	"fmt"
	"strings"
)

// CompatibilityRequest captures a candidate Runtime × Agent × Provider × Mode
// combination evaluated before init persistence or sandbox launch.
type CompatibilityRequest struct {
	Runtime                      RuntimePlugin
	Agent                        AgentPlugin
	ProviderCaps                 map[string]ProviderCapabilities
	Endpoints                    []InferenceEndpoint
	SelectedModel                string
	Isolation                    Isolation
	NetworkMode                  NetworkMode
	UseACP                       bool
	UseRemoteMCP                 bool
	UseBrowserMCP                bool
	HasPorts                     bool
	GuestCredentialsAcknowledged bool
}

// ValidateCompatibility enforces the cross-axis capability negotiation matrix
// so incompatible combinations fail closed upfront with consistent diagnostics
// across wizards and launch paths.
func ValidateCompatibility(req CompatibilityRequest) error {
	if req.Runtime == nil {
		return fmt.Errorf("no runtime selected for compatibility check")
	}
	if req.Agent == nil {
		return fmt.Errorf("no agent selected for compatibility check")
	}

	rtMeta := req.Runtime.Meta()
	rtCaps := req.Runtime.Capabilities()
	agMeta := req.Agent.Meta()
	agCaps := req.Agent.Capabilities()

	iso := req.Isolation
	if iso == "" {
		iso = IsolationFull
	}
	if !iso.Valid() {
		return fmt.Errorf("invalid isolation level %q (expected full or backend)", iso)
	}

	netMode := req.NetworkMode
	if netMode == "" {
		netMode = NetworkModeStrict
	}
	if !netMode.Valid() {
		return fmt.Errorf("invalid network mode %q (expected strict, registries, or open)", netMode)
	}

	if iso == IsolationBackend {
		if agCaps.RequiresFullIsolation {
			return fmt.Errorf("agent %s requires full isolation: it does not support backend mode; use --isolation full", agMeta.DisplayName)
		}
		if !rtCaps.SupportsBackendMode {
			return fmt.Errorf("runtime %s does not support backend isolation; use --isolation full", rtMeta.DisplayName)
		}
	}

	if req.UseACP {
		if iso != IsolationFull {
			return fmt.Errorf("ACP requires full isolation")
		}
		if !rtCaps.SupportsNonTTYStream {
			return fmt.Errorf("runtime %s does not support non-TTY ACP streams", rtMeta.DisplayName)
		}
		if !agCaps.SupportsACP {
			return fmt.Errorf("agent %s does not support ACP", agMeta.DisplayName)
		}
	}

	if req.UseRemoteMCP && !agCaps.SupportsRemoteMCP {
		return fmt.Errorf("agent %s does not support remote MCP connectors", agMeta.DisplayName)
	}
	if req.UseBrowserMCP {
		if !agCaps.SupportsBrowserMCP {
			return fmt.Errorf("agent %s does not support the browser MCP profile", agMeta.DisplayName)
		}
		if !rtCaps.SupportsBrowserImage {
			return fmt.Errorf("runtime %s does not provide a browser MCP image or profile", rtMeta.DisplayName)
		}
	}

	if req.HasPorts && !rtCaps.SupportsPortForward {
		return fmt.Errorf("runtime %s does not support port forwarding", rtMeta.DisplayName)
	}

	if netMode != NetworkModeStrict && !rtCaps.SupportsEgressPolicy {
		return fmt.Errorf("runtime %s does not support network policy --network %s", rtMeta.DisplayName, netMode)
	}

	anyRequiresKey := false
	seenInstances := make(map[string]bool, len(req.Endpoints))
	keyedHosts := make(map[string]string, len(req.Endpoints))
	for _, ep := range req.Endpoints {
		if err := ValidatePluginID(ep.InstanceID); err != nil {
			return fmt.Errorf("invalid provider instance ID: %w", err)
		}
		if seenInstances[ep.InstanceID] {
			return fmt.Errorf("provider %q is configured more than once", ep.InstanceID)
		}
		seenInstances[ep.InstanceID] = true
		if ep.RequiresKey {
			anyRequiresKey = true
			for _, rawHost := range ep.AllowHosts {
				host := strings.ToLower(strings.TrimSpace(rawHost))
				if host == "" {
					continue
				}
				if prev, dup := keyedHosts[host]; dup && prev != ep.InstanceID {
					return fmt.Errorf("providers %q and %q share allowed host %q: each credential must have a single destination", prev, ep.InstanceID, host)
				}
				keyedHosts[host] = ep.InstanceID
			}
		}
		needsLoopback := ep.LocalPort > 0
		if !needsLoopback && req.ProviderCaps != nil {
			needsLoopback = req.ProviderCaps[ep.Kind].RequiresHostLoop
		}
		if needsLoopback && !rtCaps.SupportsHostLoopback {
			return fmt.Errorf("provider %q requires host loopback access, which is not supported by runtime %s", ep.InstanceID, rtMeta.DisplayName)
		}
		if !ep.Protocol.Valid() {
			return fmt.Errorf("provider %q declares unknown inference protocol %q", ep.InstanceID, ep.Protocol)
		}
		if !agCaps.SupportsProtocol(ep.Protocol) {
			return fmt.Errorf("agent %s does not support protocol %q required by provider %q", agMeta.DisplayName, ep.Protocol, ep.InstanceID)
		}
	}

	if rtCaps.SecretTransport == SecretTransportPlaintext && anyRequiresKey && !req.GuestCredentialsAcknowledged {
		return fmt.Errorf("runtime %s passes credentials in plaintext into the guest; confirm explicitly with --acknowledge-guest-credentials", rtMeta.DisplayName)
	}

	if sel := strings.TrimSpace(req.SelectedModel); sel != "" {
		parsed, err := ParseStrictModelRef(sel)
		if err != nil {
			return err
		}
		instanceID, modelID := parsed.InstanceID, parsed.ModelID
		if len(req.Endpoints) > 0 {
			var matched *InferenceEndpoint
			configured := make([]string, 0, len(req.Endpoints))
			for i := range req.Endpoints {
				configured = append(configured, req.Endpoints[i].InstanceID)
				if req.Endpoints[i].InstanceID == instanceID {
					matched = &req.Endpoints[i]
				}
			}
			if matched == nil {
				return fmt.Errorf("model %q references unconfigured provider %q (configured providers: %s)", sel, instanceID, strings.Join(configured, ", "))
			}
			if agCaps.RequiresReliableToolStream {
				if model, found := matched.FindModel(modelID); found && !model.Capabilities.SupportsStreamingToolCalls() {
					note := strings.TrimSpace(model.Capabilities.StreamingToolCallsNote)
					if note == "" {
						note = "streaming tool calls are unreliable for this model"
					}
					return fmt.Errorf("model %q is incompatible with agent %s: %s", sel, agMeta.DisplayName, note)
				}
			}
		}
	}

	return nil
}
