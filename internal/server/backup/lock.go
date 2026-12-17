package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// LockName is the lock file inside the server's data directory. It is shared
// by `tempest backup` (which holds it for the whole backup) and the demo-mode
// reset job (which skips a reset while a backup holds it). An flock is used
// rather than a sentinel file so a crashed process releases it automatically.
const LockName = "backup.lock"

// ErrLocked is returned by TryAcquireLock when another backup or a demo reset
// already holds the lock.
var ErrLocked = errors.New("another backup or demo reset is in progress")

// Lock is a held advisory lock on <sandstormDir>/backup.lock. Release it when
// the operation finishes.
type Lock struct {
	f *os.File
}

// LockPath returns the path of the backup/reset lock for a data directory.
func LockPath(sandstormDir string) string {
	return filepath.Join(sandstormDir, LockName)
}

// AcquireLock takes the lock, waiting for a concurrent backup/reset to finish.
// A backup uses this so two backups serialize instead of interleaving.
func AcquireLock(sandstormDir string) (*Lock, error) {
	return openLock(sandstormDir, false)
}

// TryAcquireLock takes the lock only if it is free, returning ErrLocked
// otherwise. The demo reset uses this so it can skip its run rather than block
// the timer.
func TryAcquireLock(sandstormDir string) (*Lock, error) {
	return openLock(sandstormDir, true)
}

func openLock(sandstormDir string, nonblocking bool) (*Lock, error) {
	path := LockPath(sandstormDir)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("opening backup lock %s: %w", path, err)
	}
	how := unix.LOCK_EX
	if nonblocking {
		how |= unix.LOCK_NB
	}
	if err := unix.Flock(int(f.Fd()), how); err != nil {
		_ = f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("locking %s: %w", path, err)
	}
	return &Lock{f: f}, nil
}

// Release unlocks and closes the lock file.
func (l *Lock) Release() error {
	if l == nil || l.f == nil {
		return nil
	}
	f := l.f
	l.f = nil
	unlockErr := unix.Flock(int(f.Fd()), unix.LOCK_UN)
	closeErr := f.Close()
	if unlockErr != nil {
		return unlockErr
	}
	return closeErr
}
