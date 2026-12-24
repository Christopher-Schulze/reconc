//go:build !windows

package agentsession

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/compiler"
)

// recordGitStatusCalls puts a logging git wrapper first on PATH and returns a
// reader for the status invocations it observed since the last read.
func recordGitStatusCalls(t *testing.T) func() []string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "git-calls.log")
	wrapper := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + log + "'\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() []string {
		body, err := os.ReadFile(log)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := os.Remove(log); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		var status []string
		for _, line := range strings.Split(string(body), "\n") {
			if strings.Contains(line, " status --porcelain") {
				status = append(status, line)
			}
		}
		return status
	}
}

// A new directory is named as a whole by the status of a Stop. Listing its files
// takes no second look at the repository.
func TestANewDirectoryCostsNoFurtherGitStatus(t *testing.T) {
	repo := setupPolicyRepo(t)
	gitInitHelper(t, repo)
	if result := RunSessionStart(repo, []byte(`{"session_id":"fresh","source":"startup"}`)); result.ExitCode != 0 {
		t.Fatalf("session start: %+v", result)
	}
	recordSuccessForRecapture(t, repo, "make check")
	writeFixtureFile(t, filepath.Join(repo, "package", "inner", "a.txt"), "new\n")
	if _, err := MutateSessionState(repo, "fresh", func(state SessionState) SessionState {
		state.Claims = append(state.Claims, "ci-green")
		return AppendWritePath(state, filepath.Join(repo, "package", "inner", "a.txt"))
	}); err != nil {
		t.Fatal(err)
	}
	statusCalls := recordGitStatusCalls(t)
	if result := RunStop(repo, []byte(`{"session_id":"fresh"}`)); result.ExitCode != 0 || result.Stdout != "" {
		t.Fatalf("Stop = %+v", result)
	}
	if calls := statusCalls(); len(calls) != 2 {
		t.Fatalf("Stop observed Git status %d times, want 2: %q", len(calls), calls)
	}
}

// A policy below the top of the checkout judges a new directory like one at the
// top, whether a tool reported the file or Git found it, and also when all of
// its own directory is new.
func TestStopJudgesANewDirectoryBelowANestedPolicy(t *testing.T) {
	for name, test := range map[string]struct{ reported, tracked bool }{
		"reported": {true, true}, "found by Git": {false, true}, "nothing committed yet": {true, false},
	} {
		t.Run(name, func(t *testing.T) {
			policy := setupPolicyRepo(t)
			checkout := t.TempDir()
			repo := filepath.Join(checkout, "project")
			if err := os.Rename(policy, repo); err != nil {
				t.Fatal(err)
			}
			writeFixtureFile(t, filepath.Join(repo, "policies", "rules.yml"), "rules:\n  - id: require-ci-green\n    kind: require_claim\n    when_paths: ['**/*.go']\n    claims: ['ci-green']\n    mode: block\n    message: need ci-green\n")
			if _, err := compiler.CompileRepoPolicy(repo, "test"); err != nil {
				t.Fatal(err)
			}
			if test.tracked {
				gitInitHelper(t, checkout)
				runGitGuardTestCommand(t, "-C", checkout, "add", "-A")
				runGitGuardTestCommand(t, "-C", checkout, "commit", "--quiet", "-m", "policy")
			} else {
				gitInitHelper(t, checkout)
			}
			if result := RunSessionStart(repo, []byte(`{"session_id":"nested","source":"startup"}`)); result.ExitCode != 0 {
				t.Fatalf("session start: %+v", result)
			}
			file := filepath.Join(repo, "package", "a.go")
			writeFixtureFile(t, file, "package a\n")
			if test.reported {
				if _, err := MutateSessionState(repo, "nested", func(state SessionState) SessionState {
					return AppendWritePath(state, file)
				}); err != nil {
					t.Fatal(err)
				}
			}
			if result := RunStop(repo, []byte(`{"session_id":"nested"}`)); !strings.Contains(result.Stdout, "require-ci-green") {
				t.Fatalf("the new file was not judged: %+v", result)
			}
		})
	}
}

// Git's short listing says nothing about the files in a directory that replaced
// a tracked file. A Stop judges them all the same.
func TestStopJudgesFilesInADirectoryThatReplacedAFile(t *testing.T) {
	repo := setupPolicyRepo(t)
	gitInitHelper(t, repo)
	writeFixtureFile(t, filepath.Join(repo, "src"), "one tracked file\n")
	runGitGuardTestCommand(t, "-C", repo, "add", "src")
	runGitGuardTestCommand(t, "-C", repo, "commit", "--quiet", "-m", "file")
	if result := RunSessionStart(repo, []byte(`{"session_id":"replaced","source":"startup"}`)); result.ExitCode != 0 {
		t.Fatalf("session start: %+v", result)
	}
	if err := os.Remove(filepath.Join(repo, "src")); err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(repo, "src", "a.go")
	writeFixtureFile(t, inner, "package src\n")
	if _, err := MutateSessionState(repo, "replaced", func(state SessionState) SessionState {
		return AppendWritePath(state, inner)
	}); err != nil {
		t.Fatal(err)
	}
	if result := RunStop(repo, []byte(`{"session_id":"replaced"}`)); !strings.Contains(result.Stdout, "require-ci-green") {
		t.Fatalf("the write was not judged: %+v", result)
	}
	root, err := ResolveRepoRoot(repo)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := workStateFromSnapshot(root, gitSnapshotFor(root, "normal"), nil)
	if err != nil || observed.state.Paths["src/a.go"] == "" {
		t.Fatalf("the content is not bound: %+v, %v", observed.state, err)
	}
}

func TestStopObservesGitStatusOnlyAtEvaluationBarriers(t *testing.T) {
	repo := setupPolicyRepo(t)
	gitInitHelper(t, repo)
	if err := os.MkdirAll(filepath.Join(repo, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "src", "a.go"), []byte("package src\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InitializeSessionState(repo, "observe"); err != nil {
		t.Fatal(err)
	}
	if _, err := MutateSessionState(repo, "observe", func(state SessionState) SessionState {
		state = AppendWritePath(state, "src/a.go")
		state.Claims = append(state.Claims, "ci-green")
		return state
	}); err != nil {
		t.Fatal(err)
	}
	statusCalls := recordGitStatusCalls(t)

	cold := RunStop(repo, []byte(`{"session_id":"observe","runtime":"codex"}`))
	if cold.ExitCode != 0 || cold.Stdout != "" {
		t.Fatalf("clean Stop was not released: %+v", cold)
	}
	coldCalls := statusCalls()
	for _, call := range coldCalls {
		if strings.Contains(call, "--untracked-files=all") {
			t.Fatalf("non-terminal Stop ran the complete untracked scan: %q", coldCalls)
		}
	}
	if len(coldCalls) != 2 {
		t.Fatalf("evaluating Stop observed Git status %d times, want one before and one after evaluation: %q", len(coldCalls), coldCalls)
	}

	warm := RunStop(repo, []byte(`{"session_id":"observe","runtime":"codex"}`))
	if warm.ExitCode != 0 || warm.Stdout != "" {
		t.Fatalf("warm clean Stop was not released: %+v", warm)
	}
	if warmCalls := statusCalls(); len(warmCalls) != 1 {
		t.Fatalf("report-reusing Stop observed Git status %d times, want one: %q", len(warmCalls), warmCalls)
	}
}

// Git never names a change in a project that its checkout ignores, as one in a
// home directory that is kept in Git. Its silence must not pass for a commit.
func TestAProjectThatItsCheckoutIgnoresIsJudgedLikeOneOutsideGit(t *testing.T) {
	for name, test := range map[string]struct {
		tracked bool
		governs bool
	}{"ignored": {}, "ignored with a tracked file": {tracked: true, governs: true}} {
		t.Run(name, func(t *testing.T) {
			policy := setupPolicyRepo(t)
			checkout := t.TempDir()
			repo := filepath.Join(checkout, "project")
			if err := os.Rename(policy, repo); err != nil {
				t.Fatal(err)
			}
			writeFixtureFile(t, filepath.Join(repo, "policies", "rules.yml"), "rules:\n  - id: require-ci-green\n    kind: require_claim\n    when_paths: ['**/*.go']\n    claims: ['ci-green']\n    mode: block\n    message: need ci-green\n")
			if _, err := compiler.CompileRepoPolicy(repo, "test"); err != nil {
				t.Fatal(err)
			}
			gitInitHelper(t, checkout)
			writeFixtureFile(t, filepath.Join(checkout, ".gitignore"), "*\n")
			file := filepath.Join(repo, "a.go")
			writeFixtureFile(t, file, "package a\n")
			if test.tracked {
				runGitGuardTestCommand(t, "-C", checkout, "add", "-f", "project/a.go")
				runGitGuardTestCommand(t, "-C", checkout, "commit", "--quiet", "-m", "one file")
			}
			root, err := ResolveRepoRoot(repo)
			if err != nil {
				t.Fatal(err)
			}
			if got := gitMetadataPresent(root); got != test.governs {
				t.Fatalf("Git governs the project = %t, want %t", got, test.governs)
			}
			if result := RunSessionStart(repo, []byte(`{"session_id":"ignored","source":"startup"}`)); result.ExitCode != 0 {
				t.Fatalf("session start: %+v", result)
			}
			writeFixtureFile(t, file, "package a // changed\n")
			if _, err := MutateSessionState(repo, "ignored", func(state SessionState) SessionState {
				return AppendWritePath(state, file)
			}); err != nil {
				t.Fatal(err)
			}
			if result := RunStop(repo, []byte(`{"session_id":"ignored"}`)); !strings.Contains(result.Stdout, "require-ci-green") {
				t.Fatalf("the recorded write was not judged: %+v", result)
			}
			state, err := CaptureCompletionState(repo)
			if err != nil {
				t.Fatal(err)
			}
			if state.GitAvailable != test.governs || len(state.Inputs.WritePaths) == 0 {
				t.Fatalf("completion state: Git %t, writes %q", state.GitAvailable, state.Inputs.WritePaths)
			}
		})
	}
}

// The configuration of the user can make Git add lines that say nothing about
// its answer. Anything else on stderr still leaves the answer unverified.
func TestOnlyWarningsAboutTheAnswerLeaveItUnverified(t *testing.T) {
	repo := t.TempDir()
	gitInitHelper(t, repo)
	home := t.TempDir()
	writeFixtureFile(t, filepath.Join(home, ".gitconfig"), "[core]\n\tfsyncObjectFiles = true\n")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "none"))
	root, err := ResolveRepoRoot(repo)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot := completionPolicyGitSnapshotFor(root); !snapshot.StatusOK {
		t.Fatalf("a deprecated setting of the user hides the repository: %s", snapshot.Status)
	}
	for stderr, want := range map[string]string{
		"": "", "\n": "",
		"warning: core.fsyncObjectFiles is deprecated; use core.fsync instead\n": "",
		"hint: use --reapply-cherry-picks\nhint: to include skipped commits\n":   "",
		"warning: could not open directory 'db/': Permission denied\n":           "warning: could not open directory 'db/': Permission denied",
		"hint: x\nfatal: not a git repository\n":                                 "fatal: not a git repository",
	} {
		if got := gitDiagnostic(stderr); got != want {
			t.Errorf("gitDiagnostic(%q) = %q, want %q", stderr, got, want)
		}
	}
}
