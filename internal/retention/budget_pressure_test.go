package retention

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProtectedPressureCompletesScheduleWithoutSacrificingRecentState(t *testing.T) {
	for _, test := range []struct {
		name    string
		ioError bool
	}{
		{name: "protected pressure"}, {name: "pressure and IO failure", ioError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo, stateRoot := t.TempDir(), t.TempDir()
			now := time.Now().UTC()
			project := ProjectDir(stateRoot, repo)
			protected := filepath.Join(project, "policy-decisions", "latest.json")
			recent := filepath.Join(project, "reports", "recent.json")
			expired := filepath.Join(project, "reports", "expired.json")
			orphan := filepath.Join(project, "sessions", "orphan.command-"+strings.Repeat("a", 64)+".txt")
			writeTimed(t, protected, []byte(strings.Repeat("x", 100)), now)
			writeTimed(t, recent, []byte("recent evidence"), now.Add(-time.Hour))
			writeTimed(t, expired, []byte("expired evidence"), now.Add(-30*24*time.Hour))
			writeTimed(t, orphan, []byte("orphan"), now)
			if test.ioError {
				writeTimed(t, filepath.Join(repo, ".reconc", "cache"), []byte("not a directory"), now)
			}
			policy := DefaultPolicy()
			policy.StateTotalBytes = 50
			options := Options{RepoRoot: repo, StateRoot: stateRoot, Policy: policy, Now: now, TempRoot: t.TempDir()}
			report := RunIfDue(options)
			if !report.Ran || !strings.Contains(strings.Join(report.Errors, "\n"), "protected state uses") {
				t.Fatalf("pressure missing: %+v", report)
			}
			for _, path := range []string{protected, recent} {
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("usable state lost: %s: %v", path, err)
				}
			}
			for _, path := range []string{expired, orphan} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("reclaimable state survived: %s: %v", path, err)
				}
			}
			_, markerErr := os.Stat(retentionMarkerPath(options))
			if test.ioError {
				if !os.IsNotExist(markerErr) || len(report.Errors) <= report.budgetErrors {
					t.Fatalf("IO failure was hidden: %+v marker=%v", report, markerErr)
				}
				return
			}
			if markerErr != nil {
				t.Fatal(markerErr)
			}
			options.Now = now.Add(policy.Interval - time.Second)
			if next := RunIfDue(options); next.Ran || len(next.Errors) != 0 {
				t.Fatalf("pressure retried before interval: %+v", next)
			}
			options.Now = now.Add(policy.Interval)
			if next := RunIfDue(options); !next.Ran || len(next.Errors) != 1 {
				t.Fatalf("due pressure was not checked once: %+v", next)
			}
		})
	}
}
