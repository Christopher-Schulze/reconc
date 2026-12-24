package retention

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"reconc.dev/reconc/internal/filelock"
	"reconc.dev/reconc/internal/privatefs"
)

func routineOptions(t *testing.T) Options {
	t.Helper()
	return Options{RepoRoot: t.TempDir(), StateRoot: t.TempDir(), TempRoot: t.TempDir(), Policy: DefaultPolicy(), Now: time.Now().UTC()}
}

func TestRoutineRetentionDoesNotWaitForAPassInProgress(t *testing.T) {
	for _, name := range []string{"project", "owned-temp", "project-root"} {
		t.Run(name, func(t *testing.T) {
			options := routineOptions(t)
			path := map[string]string{
				"project":      filepath.Join(ProjectDir(options.StateRoot, options.RepoRoot), ".retention.lock"),
				"owned-temp":   filepath.Join(options.StateRoot, ".owned-temp-retention.lock"),
				"project-root": filepath.Join(options.StateRoot, ProjectRootRetentionLockName),
			}[name]
			lock, err := privatefs.OpenLock(path)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			unlock, err := filelock.TryLock(lock)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = unlock() }()
			started := time.Now()
			if report := RunIfDue(options); len(report.Errors) != 0 {
				t.Fatalf("report = %+v", report)
			}
			if took := time.Since(started); took > 3*time.Second {
				t.Fatalf("a hook would have waited %s", took)
			}
		})
	}
}

// endingContext ends after a number of questions.
type endingContext struct {
	context.Context
	left int
}

func (ctx *endingContext) Err() error {
	if ctx.left--; ctx.left < 0 {
		return context.DeadlineExceeded
	}
	return nil
}

func TestProjectRetentionGoesOnAfterItsLimit(t *testing.T) {
	options := routineOptions(t)
	old := options.Now.Add(-90 * 24 * time.Hour)
	for _, key := range []string{"00000000000000aa", "00000000000000bb", "00000000000000cc"} {
		project := filepath.Join(options.StateRoot, "projects", key)
		writeTimed(t, filepath.Join(project, "sessions", "a.json"), []byte("{}"), old)
		for _, directory := range []string{filepath.Join(project, "sessions"), project} {
			if err := os.Chtimes(directory, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	remaining := func() int {
		entries, err := os.ReadDir(filepath.Join(options.StateRoot, "projects"))
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	var report Report
	pruneProjectRootsIntervalContext(&endingContext{Context: context.Background(), left: 5}, options, false, &report)
	if left := remaining(); left != 2 {
		t.Fatalf("%d projects left after the limit, want 2 (%+v)", left, report)
	}
	pruneProjectRootsIntervalContext(context.Background(), options, false, &report)
	if left := remaining(); left != 0 || len(report.Errors) != 0 {
		t.Fatalf("%d projects left after the next pass (%+v)", left, report)
	}
}

// A hook that is slow or finds a lot to remove leaves the rest to the next one,
// without a warning and without the marker that would end the work.
func TestEveryRoutinePassGetsOnUntilNothingIsLeft(t *testing.T) {
	limit := routineRemovalLimit
	routineRemovalLimit = 0
	t.Cleanup(func() { routineRemovalLimit = limit })
	options := routineOptions(t)
	old := options.Now.Add(-90 * 24 * time.Hour)
	keys := []string{"00000000000000aa", "00000000000000bb", "00000000000000cc"}
	for _, key := range keys {
		project := filepath.Join(options.StateRoot, "projects", key)
		writeTimed(t, filepath.Join(project, "sessions", "a.json"), []byte("{}"), old)
		for _, directory := range []string{filepath.Join(project, "sessions"), project} {
			if err := os.Chtimes(directory, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	for want := len(keys) - 1; want >= 0; want-- {
		report := RunIfDue(options)
		left := 0
		for _, key := range keys {
			if _, err := os.Stat(filepath.Join(options.StateRoot, "projects", key)); err == nil {
				left++
			}
		}
		_, markerErr := os.Stat(retentionMarkerPath(options))
		if left != want || len(report.Errors) != 0 || (markerErr == nil) != (want == 0) {
			t.Fatalf("%d projects left, want %d; marker = %v, report = %+v", left, want, markerErr, report)
		}
	}
}

func TestRetentionRunsAfterTheClockWasAhead(t *testing.T) {
	options := routineOptions(t)
	if report := RunIfDue(options); !report.Ran {
		t.Fatalf("first pass: %+v", report)
	}
	ahead := time.Now().Add(5 * 365 * 24 * time.Hour)
	if err := publishRetentionMarker(retentionMarkerPath(options), ahead); err != nil {
		t.Fatal(err)
	}
	if report := RunIfDue(options); !report.Ran {
		t.Fatal("a marker from the future keeps retention off")
	}
	if report := RunIfDue(options); report.Ran {
		t.Fatal("the pass did not replace the marker from the future")
	}
}

func TestRetentionRemovesTemporaryFilesOfKilledHooks(t *testing.T) {
	options := routineOptions(t)
	project := ProjectDir(options.StateRoot, options.RepoRoot)
	abandoned := filepath.Join(project, ".active-session.txt.00112233445566778899aabbccddeeff.tmp")
	recent := filepath.Join(project, "hook-liveness", "claude", ".claude-stop.seen.00112233445566778899aabbccddeeff.tmp")
	writeTimed(t, abandoned, []byte("s"), options.Now.Add(-3*time.Hour))
	writeTimed(t, recent, []byte("s"), options.Now)
	script := filepath.Join(options.TempRoot, "reconc-script-123")
	writeTimed(t, filepath.Join(script, "program-1"), []byte("s"), options.Now.Add(-3*time.Hour))
	if err := os.Chtimes(script, options.Now.Add(-3*time.Hour), options.Now.Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if report := Run(options); len(report.Errors) != 0 {
		t.Fatalf("report = %+v", report)
	}
	if _, err := os.Stat(abandoned); !os.IsNotExist(err) {
		t.Fatalf("the abandoned file is still there: %v", err)
	}
	if _, err := os.Stat(script); !os.IsNotExist(err) {
		t.Fatalf("the abandoned script copy is still there: %v", err)
	}
	if _, err := os.Stat(recent); err != nil {
		t.Fatalf("a file that may still be in use is gone: %v", err)
	}
}

// On a shared server another user's directory is neither readable nor ours.
func TestRetentionLeavesTheTemporaryDirectoriesOfOtherUsersAlone(t *testing.T) {
	options := routineOptions(t)
	old := options.Now.Add(-3 * time.Hour)
	for _, name := range []string{"reconc-script-foreign", "reconc-script-own"} {
		directory := filepath.Join(options.TempRoot, name)
		writeTimed(t, filepath.Join(directory, "program"), []byte("s"), old)
		if err := os.Chtimes(directory, old, old); err != nil {
			t.Fatal(err)
		}
	}
	foreign := filepath.Join(options.TempRoot, "reconc-script-foreign")
	if err := os.Chmod(foreign, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(foreign, 0o700) })
	owned := ownedByCurrentUser
	ownedByCurrentUser = func(info os.FileInfo) bool { return info.Name() != filepath.Base(foreign) }
	t.Cleanup(func() { ownedByCurrentUser = owned })
	if report := RunIfDue(options); len(report.Errors) != 0 || !report.Ran {
		t.Fatalf("report = %+v", report)
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatalf("the directory of another user is gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(options.TempRoot, "reconc-script-own")); !os.IsNotExist(err) {
		t.Fatalf("the own leftover is still there: %v", err)
	}
}

// The receipt of a long test run needs the observation from its start, however
// many short commands end meanwhile.
func TestReceiptLimitsKeepTheStartOfARunningCommand(t *testing.T) {
	directory, now := t.TempDir(), time.Now()
	running, ended := filepath.Join(directory, WorktreeStartPrefix+"running.json"), filepath.Join(directory, WorktreeStartPrefix+"ended.json")
	writeTimed(t, running, []byte("{}"), now.Add(-20*time.Minute))
	writeTimed(t, ended, []byte("{}"), now.Add(-48*time.Hour))
	for index := range 130 {
		at := now.Add(-time.Duration(130-index) * time.Second)
		writeTimed(t, filepath.Join(directory, fmt.Sprintf("r%03d.json", index)), fmt.Appendf(nil, `{"command":"ls","completed_at":%q}`, at.Format(time.RFC3339Nano)), at)
	}
	if err := BoundWorktreeProofs(directory, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(running); err != nil {
		t.Fatalf("the start of a running command is gone: %v", err)
	}
	if _, err := os.Stat(ended); !os.IsNotExist(err) {
		t.Fatalf("the start of a command from the day before yesterday stays: %v", err)
	}
}
