package backup

import (
	"errors"
	"testing"
)

func TestBackupLockExcludesSecondHolder(t *testing.T) {
	dir := t.TempDir()

	lock, err := AcquireLock(dir)
	if err != nil {
		t.Fatalf("AcquireLock: %v", err)
	}
	if _, err := TryAcquireLock(dir); !errors.Is(err, ErrLocked) {
		t.Fatalf("TryAcquireLock while held: got %v, want ErrLocked", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	second, err := TryAcquireLock(dir)
	if err != nil {
		t.Fatalf("TryAcquireLock after release: %v", err)
	}
	if err := second.Release(); err != nil {
		t.Fatalf("Release second: %v", err)
	}
}
