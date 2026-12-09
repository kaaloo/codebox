package rtutil

import (
	"fmt"
	"sort"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

// DefaultBackendPort is the reserved default TCP port for backend-mode servers.
const DefaultBackendPort = 4096

// EffectiveBackendPort returns port when valid (1..65535), or DefaultBackendPort.
func EffectiveBackendPort(port int) uint16 {
	if port > 0 && port <= 65535 {
		return uint16(port)
	}
	return DefaultBackendPort
}

// ValidatePortMappings checks user-owned TCP mappings and sorts them by host
// port so manifests and reconcile records stay deterministic.
func ValidatePortMappings(ports []plugin.PortMapping, reservedBackendPort uint16) error {
	if reservedBackendPort == 0 {
		reservedBackendPort = DefaultBackendPort
	}
	seen := make(map[uint16]bool, len(ports))
	for _, p := range ports {
		if p.Host == 0 || p.Guest == 0 {
			return fmt.Errorf("les ports du poste et de la sandbox doivent être compris entre 1 et 65535")
		}
		if p.Host == reservedBackendPort {
			return fmt.Errorf("le port du poste %d est réservé au serveur backend", reservedBackendPort)
		}
		if p.Guest == reservedBackendPort {
			return fmt.Errorf("le port de la sandbox %d est réservé au serveur backend", reservedBackendPort)
		}
		if seen[p.Host] {
			return fmt.Errorf("le port du poste %d est mappé plusieurs fois", p.Host)
		}
		seen[p.Host] = true
	}
	sort.Slice(ports, func(i, j int) bool { return ports[i].Host < ports[j].Host })
	return nil
}

// EqualPortMappings reports whether a and b contain identical mappings in order.
func EqualPortMappings(a, b []plugin.PortMapping) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// PortMappingsChanged reports whether effective port forwarding configuration drifted.
func PortMappingsChanged(appliedConfigured bool, applied, desired []plugin.PortMapping, desiredConfigured bool) bool {
	return appliedConfigured != desiredConfigured || !EqualPortMappings(applied, desired)
}

// FormatPortList renders sorted unique ports, collapsing runs of 3+ contiguous
// ports into start-end ranges (e.g. "3000-3002, 4096").
func FormatPortList(ports []uint16) string {
	if len(ports) == 0 {
		return ""
	}
	sorted := append([]uint16(nil), ports...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	uniq := sorted[:0]
	for _, p := range sorted {
		if len(uniq) == 0 || uniq[len(uniq)-1] != p {
			uniq = append(uniq, p)
		}
	}
	var parts []string
	for i := 0; i < len(uniq); {
		j := i
		for j+1 < len(uniq) && uniq[j+1] == uniq[j]+1 {
			j++
		}
		switch {
		case j-i >= 2:
			parts = append(parts, fmt.Sprintf("%d-%d", uniq[i], uniq[j]))
		case j-i == 1:
			parts = append(parts, fmt.Sprintf("%d", uniq[i]), fmt.Sprintf("%d", uniq[j]))
		default:
			parts = append(parts, fmt.Sprintf("%d", uniq[i]))
		}
		i = j + 1
	}
	return strings.Join(parts, ", ")
}
