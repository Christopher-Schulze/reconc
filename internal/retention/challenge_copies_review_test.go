package retention

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Another repository's challenge starts and ends during the cleanup.
func TestPruneBesideRunningChallenges(t *testing.T) {
	state := t.TempDir()
	root := filepath.Join(state, challengeCopiesName)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !stop.Load() {
			name := filepath.Join(root, "other")
			_ = os.WriteFile(name, nil, 0o600)
			_ = os.Remove(name)
		}
	}()
	for deadline := time.Now().Add(500 * time.Millisecond); time.Now().Before(deadline); {
		report := Report{}
		pruneChallengeCopies(Options{StateRoot: state}, &report)
		if len(report.Errors) > 0 {
			t.Error(strings.Join(report.Errors, "\n"))
			break
		}
	}
	stop.Store(true)
	<-done
}
