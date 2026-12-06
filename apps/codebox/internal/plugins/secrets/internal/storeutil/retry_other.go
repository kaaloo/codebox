//go:build !windows

package storeutil

import (
	"os"
	"syscall"
)

// IsTransientFilesystemError reports false on non-Windows platforms.
func IsTransientFilesystemError(error) bool { return false }

func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}
