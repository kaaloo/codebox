package storeutil

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// DefaultUserConfigDir returns the host user configuration directory for
// codebox, matching the existing CLI layout without importing internal/codebox.
func DefaultUserConfigDir() (string, error) {
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, "codebox"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "codebox"), nil
}

// DefaultStateDir returns the host state directory (~/.local/state/codebox).
func DefaultStateDir() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".local", "state", "codebox")
	}
	return filepath.Join(".local", "state", "codebox")
}

// DecodeStrictJSON unmarshals raw JSON into dst while rejecting unknown fields
// and trailing tokens. Empty/whitespace input leaves dst unchanged.
func DecodeStrictJSON(raw []byte, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("données JSON supplémentaires inattendues")
	}
	return nil
}

// RetryFilesystemOperation retries a single filesystem operation when
// retryable classifies err as transient (e.g. Windows antivirus/indexer
// sharing violations), preserving the final error at the bound.
func RetryFilesystemOperation(operation func() error, retryable func(error) bool) error {
	if retryable == nil {
		retryable = IsTransientFilesystemError
	}
	delay := 10 * time.Millisecond
	for attempt := 0; ; attempt++ {
		err := operation()
		if err == nil || !retryable(err) || attempt >= 7 {
			return err
		}
		time.Sleep(delay)
		delay *= 2
	}
}

// AtomicWriteOwnerOnly writes data to a temporary 0600 file in the target
// directory and renames it over targetPath with transient-error retry.
// Callers must verify directory and target symlink constraints before writing.
func AtomicWriteOwnerOnly(targetPath, tempPattern string, data []byte) error {
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, tempPattern)
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return RetryFilesystemOperation(func() error {
		return os.Rename(tmpName, targetPath)
	}, IsTransientFilesystemError)
}

// FileLock serializes host-local read-modify-write mutations across processes
// using an O_CREATE|O_EXCL lockfile with stale-PID reclamation.
type FileLock struct {
	Path                 string
	WaitTimeout          time.Duration
	PollInterval         time.Duration
	RetryableCreateError func(error) bool
}

var fileLockTokenCounter uint64

// Acquire takes the advisory cross-process lock, waiting up to WaitTimeout.
func (l *FileLock) Acquire() (func(), error) {
	if l.Path == "" {
		return nil, errors.New("chemin de verrou vide")
	}
	dir := filepath.Dir(l.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	waitTimeout := l.WaitTimeout
	if waitTimeout <= 0 {
		waitTimeout = 30 * time.Second
	}
	pollInterval := l.PollInterval
	if pollInterval <= 0 {
		pollInterval = 50 * time.Millisecond
	}
	retryableCreate := l.RetryableCreateError
	if retryableCreate == nil {
		retryableCreate = IsTransientFilesystemError
	}

	started := time.Now()
	ownerToken := nextLockToken()
	stealPath := l.Path + ".steal"
	firstAttempt := true
	var lastReadErr error

	for {
		if !firstAttempt && time.Since(started) >= waitTimeout {
			if lastReadErr != nil {
				return nil, lastReadErr
			}
			return nil, lockWaitError(l.Path, stealPath, waitTimeout)
		}
		firstAttempt = false

		err := createExclusiveFile(l.Path, ownerToken, 0o600)
		if err == nil {
			return func() { removeLockIfOwned(l.Path, ownerToken) }, nil
		}
		if !os.IsExist(err) {
			if retryableCreate(err) {
				lastReadErr = fmt.Errorf("création du verrou %s : %w", l.Path, err)
				time.Sleep(pollInterval)
				continue
			}
			return nil, err
		}

		// Refuse a symlinked lockfile instead of following it.
		if info, lerr := os.Lstat(l.Path); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("le verrou %s ne doit pas être un lien symbolique", l.Path)
		}

		data, rerr := os.ReadFile(l.Path)
		if rerr != nil {
			if os.IsNotExist(rerr) {
				continue
			}
			lastReadErr = fmt.Errorf("lecture du verrou %s : %w", l.Path, rerr)
			if time.Since(started) < waitTimeout {
				time.Sleep(pollInterval)
				continue
			}
			return nil, lastReadErr
		}
		pid, hasPID := parseLockPID(data)
		if hasPID && processAlive(pid) {
			if time.Since(started) >= waitTimeout {
				return nil, lockWaitError(l.Path, stealPath, waitTimeout)
			}
			time.Sleep(pollInterval)
			continue
		}
		if !hasPID {
			time.Sleep(20 * time.Millisecond)
			fresh, ferr := os.ReadFile(l.Path)
			if ferr != nil || !bytes.Equal(fresh, data) {
				continue
			}
		}

		stealToken := nextLockToken()
		if serr := createExclusiveFile(stealPath, stealToken, 0o600); serr != nil {
			if os.IsExist(serr) {
				if info, lerr := os.Lstat(stealPath); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
					return nil, fmt.Errorf("le marqueur de reprise %s ne doit pas être un lien symbolique", stealPath)
				}
				reapStaleLockMarker(stealPath)
				if time.Since(started) >= waitTimeout {
					return nil, lockWaitError(l.Path, stealPath, waitTimeout)
				}
				time.Sleep(pollInterval)
				continue
			}
			return nil, serr
		}
		if !lockFileOwned(stealPath, stealToken) {
			continue
		}
		fresh, rerr2 := os.ReadFile(l.Path)
		if rerr2 != nil {
			removeLockIfOwned(stealPath, stealToken)
			continue
		}
		freshPID, freshHasPID := parseLockPID(fresh)
		if bytes.Equal(fresh, data) && (!freshHasPID || !processAlive(freshPID)) && lockFileOwned(stealPath, stealToken) {
			_ = os.Remove(l.Path)
		}
		removeLockIfOwned(stealPath, stealToken)
	}
}

func createExclusiveFile(path string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(path)
		return werr
	}
	if cerr != nil {
		_ = os.Remove(path)
		return cerr
	}
	return nil
}

func nextLockToken() []byte {
	seq := atomic.AddUint64(&fileLockTokenCounter, 1)
	return []byte(fmt.Sprintf("%d %d %d\n", os.Getpid(), time.Now().UnixNano(), seq))
}

func parseLockPID(data []byte) (int, bool) {
	var pid int
	if _, err := fmt.Sscanf(string(data), "%d", &pid); err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

func lockFileOwned(path string, token []byte) bool {
	var data []byte
	err := RetryFilesystemOperation(func() error {
		var rerr error
		data, rerr = os.ReadFile(path)
		return rerr
	}, IsTransientFilesystemError)
	return err == nil && bytes.Equal(data, token)
}

func removeLockIfOwned(path string, token []byte) {
	if !lockFileOwned(path, token) {
		return
	}
	delay := 10 * time.Millisecond
	for attempt := 0; ; attempt++ {
		err := os.Remove(path)
		if err == nil || os.IsNotExist(err) || attempt >= 7 {
			return
		}
		if !lockFileOwned(path, token) {
			return
		}
		time.Sleep(delay)
		delay *= 2
	}
}

func reapStaleLockMarker(path string) {
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	pid, hasPID := parseLockPID(data)
	if hasPID && processAlive(pid) {
		return
	}
	if !hasPID {
		time.Sleep(20 * time.Millisecond)
		fresh, rerr := os.ReadFile(path)
		if rerr != nil || !bytes.Equal(fresh, data) {
			return
		}
		if pid, hasPID = parseLockPID(fresh); hasPID && processAlive(pid) {
			return
		}
	}
	seq := atomic.AddUint64(&fileLockTokenCounter, 1)
	quarantine := fmt.Sprintf("%s.stale-%d-%d-%d", path, os.Getpid(), time.Now().UnixNano(), seq)
	if err := os.Rename(path, quarantine); err != nil {
		return
	}
	moved, err := os.ReadFile(quarantine)
	if err != nil {
		_ = os.Remove(quarantine)
		return
	}
	movedPID, movedHasPID := parseLockPID(moved)
	if (!bytes.Equal(moved, data) && !movedHasPID) || (movedHasPID && processAlive(movedPID)) {
		if err := createExclusiveFile(path, moved, 0o600); err == nil {
			_ = os.Remove(quarantine)
		}
		return
	}
	_ = os.Remove(quarantine)
}

func lockWaitError(lockPath, stealPath string, waited time.Duration) error {
	if data, err := os.ReadFile(lockPath); err == nil {
		if pid, ok := parseLockPID(data); ok && processAlive(pid) {
			return fmt.Errorf("délai dépassé après %s en attente du verrou %s détenu par le PID %d", waited, lockPath, pid)
		}
	}
	if data, err := os.ReadFile(stealPath); err == nil {
		if pid, ok := parseLockPID(data); ok {
			return fmt.Errorf("délai dépassé après %s en attente du verrou %s ; le marqueur de reprise %s est détenu par le PID %d", waited, lockPath, stealPath, pid)
		}
	}
	return fmt.Errorf("délai dépassé après %s en attente du verrou %s", waited, lockPath)
}
