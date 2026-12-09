//go:build !windows

package rtutil

func isTransientFilesystemError(error) bool { return false }
