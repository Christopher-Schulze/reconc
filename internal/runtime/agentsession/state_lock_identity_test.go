package agentsession

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"reconc.dev/reconc/internal/filelock"
)

// Retention removes an idle lock file while it holds its lock. A hook that was
// waiting for that file must not enter next to one that locks the new file.
func TestStateLockIsHeldOnTheFileItNames(t *testing.T) {
	t.Setenv(StateRootEnv, t.TempDir())
	root, err := ResolveRepoRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lockPath := sessionLockPath(root, "waiting")
	if err := withSessionLock(root, "waiting", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	retention, err := os.OpenFile(lockPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer retention.Close()
	unlock, err := filelock.TryLock(retention)
	if err != nil {
		t.Fatal(err)
	}
	alone := make(chan bool, 1)
	finished := make(chan error, 1)
	go func() {
		finished <- withSessionLock(root, "waiting", func() error {
			other, err := os.OpenFile(filepath.Clean(lockPath), os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				return err
			}
			defer other.Close()
			release, err := filelock.TryLock(other)
			alone <- filelock.IsContended(err)
			if err == nil {
				return release()
			}
			return nil
		})
	}()
	time.Sleep(50 * time.Millisecond)
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	if !<-alone {
		t.Error("a second process can hold the same session lock")
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}
