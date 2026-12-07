//go:build windows

package rtutil

import (
	"errors"

	"golang.org/x/sys/windows"
)

func isTransientFilesystemError(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}
