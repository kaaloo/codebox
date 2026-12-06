package plugin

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
		return fmt.Errorf("aucun runtime sélectionné pour vérifier la compatibilité")
	}
	if req.Agent == nil {
		return fmt.Errorf("aucun agent sélectionné pour vérifier la compatibilité")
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
		return fmt.Errorf("niveau d'isolation invalide %q (attendu : full ou backend)", iso)
	}

	netMode := req.NetworkMode
	if netMode == "" {
		netMode = NetworkModeStrict
	}
	if !netMode.Valid() {
		return fmt.Errorf("mode réseau invalide %q (attendu : strict, registries ou open)", netMode)
	}

	if iso == IsolationBackend {
		if agCaps.RequiresFullIsolation {
			return fmt.Errorf("l'agent %s nécessite l'isolation full : il ne prend pas en charge le mode backend ; utilisez --isolation full", agMeta.DisplayName)
		}
		if !rtCaps.SupportsBackendMode {
			return fmt.Errorf("le runtime %s ne prend pas en charge l'isolation backend ; utilisez --isolation full", rtMeta.DisplayName)
		}
	}

	if req.UseACP {
		if iso != IsolationFull {
			return fmt.Errorf("ACP nécessite l'isolation full")
		}
		if !rtCaps.SupportsNonTTYStream {
			return fmt.Errorf("le runtime %s ne prend pas en charge les flux ACP non-TTY", rtMeta.DisplayName)
		}
		if !agCaps.SupportsACP {
			return fmt.Errorf("l'agent %s ne prend pas en charge ACP", agMeta.DisplayName)
		}
	}

	if req.UseRemoteMCP && !agCaps.SupportsRemoteMCP {
		return fmt.Errorf("l'agent %s ne prend pas en charge les connecteurs MCP distants", agMeta.DisplayName)
	}
	if req.UseBrowserMCP {
		if !agCaps.SupportsBrowserMCP {
			return fmt.Errorf("l'agent %s ne prend pas en charge le profil navigateur MCP", agMeta.DisplayName)
		}
		if !rtCaps.SupportsBrowserImage {
			return fmt.Errorf("le runtime %s ne fournit pas d'image ou de profil navigateur MCP", rtMeta.DisplayName)
		}
	}

	if req.HasPorts && !rtCaps.SupportsPortForward {
		return fmt.Errorf("le runtime %s ne prend pas en charge la redirection de ports", rtMeta.DisplayName)
	}

	if netMode != NetworkModeStrict && !rtCaps.SupportsEgressPolicy {
		return fmt.Errorf("le runtime %s ne prend pas en charge la politique réseau --network %s", rtMeta.DisplayName, netMode)
	}

	anyRequiresKey := false
	seenInstances := make(map[string]bool, len(req.Endpoints))
	keyedHosts := make(map[string]string, len(req.Endpoints))
	for _, ep := range req.Endpoints {
		if err := ValidatePluginID(ep.InstanceID); err != nil {
			return fmt.Errorf("identifiant d'instance de fournisseur invalide : %w", err)
		}
		if seenInstances[ep.InstanceID] {
			return fmt.Errorf("le fournisseur %q est configuré plusieurs fois", ep.InstanceID)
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
					return fmt.Errorf("les fournisseurs %q et %q partagent l'hôte autorisé %q : un identifiant ne doit avoir qu'une seule destination", prev, ep.InstanceID, host)
				}
				keyedHosts[host] = ep.InstanceID
			}
		}
		needsLoopback := ep.LocalPort > 0
		if !needsLoopback && req.ProviderCaps != nil {
			needsLoopback = req.ProviderCaps[ep.Kind].RequiresHostLoop
		}
		if needsLoopback && !rtCaps.SupportsHostLoopback {
			return fmt.Errorf("le fournisseur %q nécessite un accès loopback hôte non pris en charge par le runtime %s", ep.InstanceID, rtMeta.DisplayName)
		}
		if !ep.Protocol.Valid() {
			return fmt.Errorf("le fournisseur %q déclare un protocole d'inférence inconnu %q", ep.InstanceID, ep.Protocol)
		}
		if !agCaps.SupportsProtocol(ep.Protocol) {
			return fmt.Errorf("l'agent %s ne prend pas en charge le protocole %q requis par le fournisseur %q", agMeta.DisplayName, ep.Protocol, ep.InstanceID)
		}
	}

	if rtCaps.SecretTransport == SecretTransportPlaintext && anyRequiresKey && !req.GuestCredentialsAcknowledged {
		return fmt.Errorf("le runtime %s transmet les identifiants en clair dans l'invité ; confirmez explicitement avec --acknowledge-guest-credentials", rtMeta.DisplayName)
	}

	if sel := strings.TrimSpace(req.SelectedModel); sel != "" {
		instanceID, modelID, ok := strings.Cut(sel, "/")
		if !ok || instanceID == "" || modelID == "" {
			return fmt.Errorf("référence de modèle invalide %q : format attendu <fournisseur>/<modèle>", sel)
		}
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
				return fmt.Errorf("le modèle %q référence un fournisseur non configuré %q (fournisseurs configurés : %s)", sel, instanceID, strings.Join(configured, ", "))
			}
			if agCaps.RequiresReliableToolStream {
				if model, found := matched.FindModel(modelID); found && !model.Capabilities.SupportsStreamingToolCalls() {
					note := strings.TrimSpace(model.Capabilities.StreamingToolCallsNote)
					if note == "" {
						note = "les appels d'outils en streaming sont instables pour ce modèle"
					}
					return fmt.Errorf("le modèle %q est incompatible avec l'agent %s : %s", sel, agMeta.DisplayName, note)
				}
			}
		}
	}

	return nil
}
