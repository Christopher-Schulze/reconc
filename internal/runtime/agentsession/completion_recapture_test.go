package agentsession

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The closing observation of a command skips work, never changes: whatever
// happens after the first one, it equals an observation from scratch.
func TestTheClosingObservationEqualsOneFromScratch(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, repo string){
		"nothing": func(*testing.T, string) {},
		"a changed file": func(t *testing.T, repo string) {
			writeFixtureFile(t, filepath.Join(repo, "src", "a.go"), "package c\n")
		},
		"another file": func(t *testing.T, repo string) { writeFixtureFile(t, filepath.Join(repo, "initial"), "again\n") },
		"a new file": func(t *testing.T, repo string) {
			writeFixtureFile(t, filepath.Join(repo, "src", "b.go"), "package b\n")
		},
		"a removed file":     func(t *testing.T, repo string) { removeFixtureFile(t, filepath.Join(repo, "src", "a.go")) },
		"an executable file": func(t *testing.T, repo string) { chmodFixtureFile(t, filepath.Join(repo, "src", "a.go"), 0o755) },
		"a staged file":      func(t *testing.T, repo string) { runGitGuardTestCommand(t, "-C", repo, "add", "initial") },
		"a new commit":       func(t *testing.T, repo string) { runGitGuardTestCommand(t, "-C", repo, "commit", "-qam", "next") },
		"a forgotten file": func(t *testing.T, repo string) {
			runGitGuardTestCommand(t, "-C", repo, "rm", "-q", "--cached", "-f", "initial")
		},
		"another policy": func(t *testing.T, repo string) {
			writeFixtureFile(t, filepath.Join(repo, ".reconc.yml"), "default_mode: warn\nrules: []\n")
		},
		"another lockfile": func(t *testing.T, repo string) {
			writeFixtureFile(t, filepath.Join(repo, ".reconc", "policy.lock.json"), "{}\n")
		},
		"a new session event": func(t *testing.T, repo string) {
			if _, err := MutateSessionState(repo, "scratch", func(state SessionState) SessionState {
				return AppendWritePath(state, "initial")
			}); err != nil {
				t.Fatal(err)
			}
		},
		"a new result": func(t *testing.T, repo string) { recordSuccessForRecapture(t, repo, "make test") },
	} {
		t.Run(name, func(t *testing.T) {
			repo := setupPolicyRepo(t)
			gitInitHelper(t, repo)
			if _, err := InitializeSessionState(repo, "scratch"); err != nil {
				t.Fatal(err)
			}
			recordSuccessForRecapture(t, repo, "make check")
			writeFixtureFile(t, filepath.Join(repo, "committed"), "one\n")
			runGitGuardTestCommand(t, "-C", repo, "add", "-A")
			runGitGuardTestCommand(t, "-C", repo, "commit", "-qm", "second")
			writeFixtureFile(t, filepath.Join(repo, "src", "a.go"), "package a\n")
			writeFixtureFile(t, filepath.Join(repo, "initial"), "changed\n")
			before, err := CaptureCompletionState(repo)
			if err != nil {
				t.Fatal(err)
			}
			change(t, repo)
			again, err := RecaptureCompletionState(before)
			if err != nil {
				t.Fatal(err)
			}
			scratch, err := CaptureCompletionState(repo)
			if err != nil {
				t.Fatal(err)
			}
			if again.Fingerprint != scratch.Fingerprint {
				t.Fatalf("closing observation %+v\nfrom scratch %+v", again, scratch)
			}
			if changed := again.Fingerprint != before.Fingerprint; changed != (name != "nothing") {
				t.Fatalf("reported a change: %t", changed)
			}
		})
	}
}

// Without a change it asks Git only for the status.
func TestTheClosingObservationAsksGitOnce(t *testing.T) {
	repo := setupPolicyRepo(t)
	gitInitHelper(t, repo)
	recordSuccessForRecapture(t, repo, "make check")
	writeFixtureFile(t, filepath.Join(repo, "committed"), "one\n")
	runGitGuardTestCommand(t, "-C", repo, "add", "-A")
	runGitGuardTestCommand(t, "-C", repo, "commit", "-qm", "second")
	writeFixtureFile(t, filepath.Join(repo, "initial"), "changed\n")
	calls := countGitCalls(t, "status", "ls-files", "diff", "diff-tree")
	before, err := CaptureCompletionState(repo)
	if err != nil {
		t.Fatal(err)
	}
	first := calls()
	if again, err := RecaptureCompletionState(before); err != nil || again.Fingerprint != before.Fingerprint {
		t.Fatalf("closing observation: %v", err)
	}
	if first != 3 || calls()-first != 1 {
		t.Fatalf("%d Git processes for the first observation and %d for the second, want 3 and 1", first, calls()-first)
	}
}

func recordSuccessForRecapture(t *testing.T, repo, command string) {
	t.Helper()
	root, err := ResolveRepoRoot(repo)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := captureWorkState(root)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := publishWorktreeResult(root, observed.state, nil, commandRun{command: command, outcome: "success", startedAt: time.Now()})
	if err != nil || stored == "" {
		t.Fatalf("store result: %q, %v", stored, err)
	}
}

func removeFixtureFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func chmodFixtureFile(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}
