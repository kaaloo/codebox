//go:build windows

package storeutil

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// IsTransientFilesystemError classifies Windows antivirus/indexer sharing and
// lock violations that may clear on a bounded retry.
func IsTransientFilesystemError(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}

func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	_ = p.Release()
	return true
}
