package rtutil

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	defaultInstanceLockWaitTimeout  = 30 * time.Second
	defaultInstanceLockPollInterval = 50 * time.Millisecond
)

// InstanceLockPath returns the host-side lockfile path that serializes
// cross-process lifecycle and reconciliation mutations for one instance. It
// intentionally matches the legacy setup.lock path so concurrent legacy and
// plugin processes coordinate on the same lockfile.
func InstanceLockPath(stateDir, instance string) string {
	return filepath.Join(InstanceStateDir(stateDir, instance), "setup.lock")
}

// InstanceLock serializes per-instance lifecycle and reconciliation mutations
// across processes using an atomic O_CREATE|O_EXCL lockfile with dead-PID
// stale takeover and bounded waiting.
type InstanceLock struct {
	Path         string
	WaitTimeout  time.Duration
	PollInterval time.Duration
}

var instanceLockTokenCounter uint64

// Acquire obtains the exclusive instance lock or fails when ctx is canceled or
// WaitTimeout expires. Callers must always invoke the returned release func.
func (l *InstanceLock) Acquire(ctx context.Context) (release func(), err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := os.MkdirAll(filepath.Dir(l.Path), 0o755); err != nil {
		return nil, err
	}
	waitTimeout := l.WaitTimeout
	if waitTimeout <= 0 {
		waitTimeout = defaultInstanceLockWaitTimeout
	}
	pollInterval := l.PollInterval
	if pollInterval <= 0 {
		pollInterval = defaultInstanceLockPollInterval
	}
	started := time.Now()
	ownerToken := instanceLockToken()
	stealPath := l.Path + ".steal"
	firstAttempt := true
	var lastReadErr error

	for {
		if err := ctx.Err(); err != nil {
			if lastReadErr != nil {
				return nil, lastReadErr
			}
			return nil, err
		}
		if !firstAttempt && time.Since(started) >= waitTimeout {
			if lastReadErr != nil {
				return nil, lastReadErr
			}
			return nil, instanceLockWaitError(l.Path, stealPath, waitTimeout)
		}
		firstAttempt = false

		err := createExclusiveFile(l.Path, ownerToken, 0o600)
		if err == nil {
			return func() { removeInstanceLockIfOwned(l.Path, ownerToken) }, nil
		}
		if !os.IsExist(err) {
			if isTransientFilesystemError(err) {
				lastReadErr = fmt.Errorf("création du verrou d'instance %s : %w", l.Path, err)
				if err := sleepContext(ctx, pollInterval); err != nil {
					return nil, err
				}
				continue
			}
			return nil, err
		}

		data, rerr := os.ReadFile(l.Path)
		if rerr != nil {
			if os.IsNotExist(rerr) {
				continue
			}
			lastReadErr = fmt.Errorf("lecture du verrou d'instance %s : %w", l.Path, rerr)
			if time.Since(started) < waitTimeout {
				if err := sleepContext(ctx, pollInterval); err != nil {
					return nil, err
				}
				continue
			}
			return nil, lastReadErr
		}

		pid, hasPID := instanceLockPID(data)
		if hasPID && processAlive(pid) {
			if time.Since(started) >= waitTimeout {
				return nil, instanceLockWaitError(l.Path, stealPath, waitTimeout)
			}
			if err := sleepContext(ctx, pollInterval); err != nil {
				return nil, err
			}
			continue
		}
		if !hasPID {
			// A freshly created lock can briefly be observed empty before its
			// owner bytes flush; re-read before treating it as abandoned.
			if err := sleepContext(ctx, 20*time.Millisecond); err != nil {
				return nil, err
			}
			fresh, ferr := os.ReadFile(l.Path)
			if ferr != nil || !bytes.Equal(fresh, data) {
				continue
			}
		}

		stealToken := instanceLockToken()
		if serr := createExclusiveFile(stealPath, stealToken, 0o600); serr != nil {
			if os.IsExist(serr) {
				reapStaleInstanceLockMarker(ctx, stealPath)
				if time.Since(started) >= waitTimeout {
					return nil, instanceLockWaitError(l.Path, stealPath, waitTimeout)
				}
				if err := sleepContext(ctx, pollInterval); err != nil {
					return nil, err
				}
				continue
			}
			return nil, serr
		}

		if !instanceLockFileOwned(stealPath, stealToken) {
			continue
		}
		fresh, rerr2 := os.ReadFile(l.Path)
		if rerr2 != nil {
			removeInstanceLockIfOwned(stealPath, stealToken)
			continue
		}
		freshPID, freshHasPID := instanceLockPID(fresh)
		if bytes.Equal(fresh, data) && (!freshHasPID || !processAlive(freshPID)) && instanceLockFileOwned(stealPath, stealToken) {
			_ = os.Remove(l.Path)
		}
		removeInstanceLockIfOwned(stealPath, stealToken)
	}
}

func createExclusiveFile(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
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

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func instanceLockWaitError(lockPath, stealPath string, waited time.Duration) error {
	if data, err := os.ReadFile(lockPath); err == nil {
		if pid, ok := instanceLockPID(data); ok && processAlive(pid) {
			return fmt.Errorf("délai dépassé après %s en attente du verrou d'instance %s détenu par le PID %d", waited, lockPath, pid)
		}
	}
	if data, err := os.ReadFile(stealPath); err == nil {
		if pid, ok := instanceLockPID(data); ok {
			return fmt.Errorf("délai dépassé après %s en attente du verrou d'instance %s ; le marqueur de reprise %s est détenu par le PID %d", waited, lockPath, stealPath, pid)
		}
	}
	return fmt.Errorf("délai dépassé après %s en attente du verrou d'instance %s", waited, lockPath)
}

func instanceLockToken() []byte {
	seq := atomic.AddUint64(&instanceLockTokenCounter, 1)
	return []byte(fmt.Sprintf("%d %d %d\n", os.Getpid(), time.Now().UnixNano(), seq))
}

func instanceLockPID(data []byte) (int, bool) {
	var pid int
	if _, err := fmt.Sscanf(string(data), "%d", &pid); err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

func instanceLockFileOwned(path string, token []byte) bool {
	var data []byte
	var err error
	delay := 10 * time.Millisecond
	for attempt := 0; attempt < 6; attempt++ {
		data, err = os.ReadFile(path)
		if err == nil || !isTransientFilesystemError(err) {
			break
		}
		time.Sleep(delay)
		delay *= 2
	}
	return err == nil && bytes.Equal(data, token)
}

func removeInstanceLockIfOwned(path string, token []byte) {
	if !instanceLockFileOwned(path, token) {
		return
	}
	delay := 10 * time.Millisecond
	for attempt := 0; ; attempt++ {
		err := os.Remove(path)
		if err == nil || os.IsNotExist(err) {
			return
		}
		if attempt >= 7 {
			return
		}
		if !instanceLockFileOwned(path, token) {
			return
		}
		time.Sleep(delay)
		delay *= 2
	}
}

func reapStaleInstanceLockMarker(ctx context.Context, path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	pid, hasPID := instanceLockPID(data)
	if hasPID && processAlive(pid) {
		return
	}
	if !hasPID {
		if err := sleepContext(ctx, 20*time.Millisecond); err != nil {
			return
		}
		fresh, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(fresh, data) {
			return
		}
		if pid, hasPID = instanceLockPID(fresh); hasPID && processAlive(pid) {
			return
		}
	}
	seq := atomic.AddUint64(&instanceLockTokenCounter, 1)
	quarantine := fmt.Sprintf("%s.stale-%d-%d-%d", path, os.Getpid(), time.Now().UnixNano(), seq)
	if err := os.Rename(path, quarantine); err != nil {
		return
	}
	moved, err := os.ReadFile(quarantine)
	if err != nil {
		_ = os.Remove(quarantine)
		return
	}
	movedPID, movedHasPID := instanceLockPID(moved)
	if (!bytes.Equal(moved, data) && !movedHasPID) || (movedHasPID && processAlive(movedPID)) {
		if err := createExclusiveFile(path, moved, 0o600); err == nil {
			_ = os.Remove(quarantine)
		}
		return
	}
	_ = os.Remove(quarantine)
}

func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		_ = p.Release()
		return true
	}
	return p.Signal(syscall.Signal(0)) == nil
}
