package codebox

import (
	"fmt"
	"math/big"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

const GuestMemoryWarningPercent = 80
const defaultGuestMemoryPercent = 75

var memorySizePattern = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?$`)

// HostResources describes the CPU and effective memory ceiling visible to
// codebox. On Linux, MemoryMB respects a smaller cgroup limit.
type HostResources struct {
	CPUs     int
	MemoryMB int
}

// DetectHostResources reports the execution host's logical CPUs and memory
// ceiling. A memory error still returns the CPU count for partial guidance.
func DetectHostResources() (HostResources, error) {
	resources := HostResources{CPUs: runtime.NumCPU()}
	bytes, err := hostMemoryBytes()
	if err != nil {
		return resources, err
	}
	resources.MemoryMB = int(bytes / (1024 * 1024))
	return resources, nil
}

// MaxGuestCPUs returns the largest whole CPU count at or below the detected
// host's logical CPU capacity.
func MaxGuestCPUs(hostCPUs int) int {
	if hostCPUs <= 0 {
		return 0
	}
	if hostCPUs > MaxSandboxCPUs {
		return MaxSandboxCPUs
	}
	return hostCPUs
}

// MaxGuestMemoryMB returns the largest whole MiB count at or below the
// detected host memory ceiling.
func MaxGuestMemoryMB(hostMemoryMB int) int {
	if hostMemoryMB <= 0 {
		return 0
	}
	if hostMemoryMB > MaxSandboxMemoryMB {
		return MaxSandboxMemoryMB
	}
	return hostMemoryMB
}

// RecommendedDefaultGuestCPUs keeps at least one logical CPU for the host
// when possible, while preserving the historical two-CPU default on larger
// machines. A single-CPU host is the unavoidable exception.
func RecommendedDefaultGuestCPUs(hostCPUs int) int {
	if hostCPUs <= 1 {
		return 1
	}
	if hostCPUs-1 < DefaultSandboxCPUs {
		return hostCPUs - 1
	}
	return DefaultSandboxCPUs
}

// RecommendedDefaultGuestMemoryMB keeps 25% of detected host memory in
// reserve when the historical 4 GiB default would use a larger share.
func RecommendedDefaultGuestMemoryMB(hostMemoryMB int) int {
	if hostMemoryMB <= 0 {
		return DefaultSandboxMemoryMB
	}
	capacityDefault := hostMemoryMB/100*defaultGuestMemoryPercent + hostMemoryMB%100*defaultGuestMemoryPercent/100
	if capacityDefault < 1 {
		capacityDefault = 1
	}
	if capacityDefault < DefaultSandboxMemoryMB {
		return capacityDefault
	}
	return DefaultSandboxMemoryMB
}

// ValidateGuestResources rejects a guest allocation above detected host
// capacity. The setting is a hard ceiling, not a recommendation.
func ValidateGuestResources(host HostResources, guestCPUs, guestMemoryMB int) error {
	if host.CPUs <= 0 || host.MemoryMB <= 0 {
		return fmt.Errorf("cannot enforce sandbox resource limits: host capacity could not be detected")
	}
	if guestCPUs < 1 {
		return fmt.Errorf("sandbox CPU request must be at least 1, got %d", guestCPUs)
	}
	if guestMemoryMB < 1 {
		return fmt.Errorf("sandbox memory request must be at least 1 MiB, got %d", guestMemoryMB)
	}
	maxCPUs := MaxGuestCPUs(host.CPUs)
	if maxCPUs < 1 {
		return fmt.Errorf("no host logical CPUs are available for the sandbox")
	}
	if guestCPUs > maxCPUs {
		return fmt.Errorf("request for %d CPUs exceeds detected host capacity (%d logical CPUs)", guestCPUs, maxCPUs)
	}
	maxMemory := MaxGuestMemoryMB(host.MemoryMB)
	if guestMemoryMB > maxMemory {
		return fmt.Errorf("memory request %s exceeds detected host capacity (%s)", FormatMemorySize(guestMemoryMB), FormatMemorySize(maxMemory))
	}
	return nil
}

// GuestResourceWarnings returns non-fatal review warnings for configurations
// that consume all logical CPUs or at least 80% of detected host memory.
func GuestResourceWarnings(host HostResources, guestCPUs, guestMemoryMB int) []string {
	if host.CPUs <= 0 || host.MemoryMB <= 0 {
		return nil
	}
	var warnings []string
	if guestCPUs >= host.CPUs {
		warnings = append(warnings, fmt.Sprintf("sandbox will use all %d logical CPUs on this host; other applications may slow down", host.CPUs))
	}
	if int64(guestMemoryMB)*100 >= int64(host.MemoryMB)*GuestMemoryWarningPercent {
		percent := float64(guestMemoryMB) * 100 / float64(host.MemoryMB)
		warnings = append(warnings, fmt.Sprintf("sandbox memory (%s) uses %.1f%% of detected host memory; the system and virtualization may run low on headroom", FormatMemorySize(guestMemoryMB), percent))
	}
	return warnings
}

// ParseMemorySize parses a positive whole number of MiB or a GiB value such
// as "4096", "4G", or "2.5G". G/GB/GiB are binary GiB (1024 MiB); fractional
// GiB is rounded down to the nearest MiB so it cannot exceed a capacity cap.
func ParseMemorySize(value string) (int, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, fmt.Errorf("memory size is empty")
	}
	upper := strings.ToUpper(value)
	unit := "MiB"
	numeric := upper
	factor := int64(1)
	for _, suffix := range []string{"GIB", "GB", "G"} {
		if strings.HasSuffix(upper, suffix) {
			numeric = strings.TrimSpace(strings.TrimSuffix(upper, suffix))
			unit = "GiB"
			factor = 1024
			break
		}
	}
	if !memorySizePattern.MatchString(numeric) {
		return 0, fmt.Errorf("must be a positive MiB count or GiB size such as 4G or 2.5G, got %q", value)
	}
	r, ok := new(big.Rat).SetString(numeric)
	if !ok || r.Sign() <= 0 {
		return 0, fmt.Errorf("must be greater than zero, got %q", value)
	}
	r.Mul(r, new(big.Rat).SetInt64(factor))
	mb := new(big.Int).Quo(r.Num(), r.Denom())
	if !mb.IsInt64() || mb.Int64() > int64(MaxSandboxMemoryMB) {
		return 0, fmt.Errorf("must not exceed %d MiB", MaxSandboxMemoryMB)
	}
	if unit == "MiB" && r.Denom().Cmp(big.NewInt(1)) != 0 {
		return 0, fmt.Errorf("MiB values must be whole numbers, got %q", value)
	}
	parsed := int(mb.Int64())
	if parsed < 1 {
		return 0, fmt.Errorf("must be at least 1 MiB, got %q", value)
	}
	return parsed, nil
}

// FormatMemorySize renders memory compactly while keeping uncommon sizes
// exact in MiB. The short G suffix is binary (GiB).
func FormatMemorySize(memoryMB int) string {
	if memoryMB > 0 && memoryMB%256 == 0 {
		quarterGiB := memoryMB / 256
		fraction := []string{"", ".25", ".5", ".75"}[quarterGiB%4]
		return strconv.Itoa(quarterGiB/4) + fraction + "G"
	}
	return strconv.Itoa(memoryMB) + " MiB"
}
