package plugins

import (
	"net"
	"strings"
)

// IsDNSName reports whether host is a canonical lowercase DNS hostname
// eligible for secret-proxy allowlists and host-bound credential references.
// It rejects single-label names, IP literals, uppercase characters, leading or
// trailing hyphens, oversized labels (>63 bytes), and oversized names (>253).
func IsDNSName(host string) bool {
	if host == "" || len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	if net.ParseIP(host) != nil {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	return true
}
