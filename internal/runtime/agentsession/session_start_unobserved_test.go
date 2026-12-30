package agentsession

import (
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/compiler"
	"reconc.dev/reconc/internal/workstate"
)

func claimStopRepo(t *testing.T) string {
	t.Helper()
	repo := setupStopBenchmarkRepo(t)
	policy := "rules:\n  - id: needs-claim\n    kind: require_claim\n    when_paths: ['src/**']\n    claims: [ci-green]\n    mode: block\n    message: claim needed\n"
	if err := os.WriteFile(filepath.Join(repo, "policies", "rules.yml"), []byte(policy), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "src", "earlier.go"), []byte("package src\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := compiler.CompileRepoPolicy(repo, "test"); err != nil {
		t.Fatal(err)
	}
	stopGenerationGit(t, repo, "add", "-A")
	stopGenerationGit(t, repo, "commit", "-m", "claim policy", "--quiet")
	return repo
}

// unreadableDirectory makes Git report a warning, which leaves the status
// unverified.
func unreadableDirectory(t *testing.T, repo string) string {
	t.Helper()
	if goruntime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory the owner cannot read")
	}
	directory := filepath.Join(repo, "database")
	if err := os.Mkdir(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(directory, 0o755) })
	return directory
}

func startAndEdit(t *testing.T, repo string, afterStart func()) {
	t.Helper()
	if started := RunSessionStart(repo, []byte(`{"session_id":"s","source":"startup"}`)); started.ExitCode != 0 {
		t.Fatalf("session start = %+v", started)
	}
	afterStart()
	// A shell command changed the file, so no host reported a write.
	if err := os.WriteFile(filepath.Join(repo, "src", "a.go"), []byte("package src // changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestStopJudgesUnreportedChangesWhenTheStartContentIsUnknown(t *testing.T) {
	t.Run("git status was unverified at the start", func(t *testing.T) {
		repo := claimStopRepo(t)
		directory := unreadableDirectory(t, repo)
		startAndEdit(t, repo, func() {
			if err := os.Chmod(directory, 0o755); err != nil {
				t.Fatal(err)
			}
		})
		stop := RunStop(repo, stopPayload(t, "s", nil))
		if !strings.Contains(stop.Stdout, "needs-claim") {
			t.Fatalf("Stop missed the change: %+v", stop)
		}
	})
	t.Run("too many changed files", func(t *testing.T) {
		repo := claimStopRepo(t)
		if err := os.Mkdir(filepath.Join(repo, "venv"), 0o755); err != nil {
			t.Fatal(err)
		}
		for index := range workstate.MaxPaths + 1 {
			if err := os.WriteFile(filepath.Join(repo, "venv", fmt.Sprintf("m%d", index)), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		startAndEdit(t, repo, func() {})
		stop := RunStop(repo, stopPayload(t, "s", nil))
		if !strings.Contains(stop.Stdout, "needs-claim") {
			t.Fatalf("Stop missed the change: %+v", stop)
		}
	})
}

func TestStopWithUnknownStartContentLeavesEarlierChangesAlone(t *testing.T) {
	repo := claimStopRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "src", "earlier.go"), []byte("package src // before the session\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := mustResolveRoot(t, repo)
	info, err := os.Lstat(filepath.Join(repo, "src", "earlier.go"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InitializeSessionState(repo, "s"); err != nil {
		t.Fatal(err)
	}
	if err := writeSessionBaseline(root, "s", sessionBaseline{ObservedAtUnixNano: fileChangeTime(info).Add(2_000_000_000).UnixNano()}); err != nil {
		t.Fatal(err)
	}
	if stop := RunStop(repo, stopPayload(t, "s", nil)); stop.ExitCode != 0 || stop.Stdout != "" {
		t.Fatalf("Stop asked for a change that was there before: %+v", stop)
	}
	if baseline, known := loadSessionBaseline(root, "s"); !known || baseline.Head == "" {
		t.Fatalf("the passing Stop did not record the content: %+v", baseline)
	}
}

// In a container Git often refuses a repository of another user, and it says what helps.
func TestStopPassesOnWhatGitRecommends(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("a shell script stands in for Git")
	}
	repo := claimStopRepo(t)
	const advice = "git config --global --add safe.directory /work"
	startAndEdit(t, repo, func() {
		directory := t.TempDir()
		script := "#!/bin/sh\nprintf 'fatal: detected dubious ownership in repository\\nTo add an exception for this directory, call:\\n\\n\\t" + advice + "\\n' >&2\nexit 128\n"
		if err := os.WriteFile(filepath.Join(directory, "git"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
	})
	stop := RunStop(repo, stopPayload(t, "s", nil))
	if stop.ExitCode != 2 || !strings.Contains(stop.Stderr, "dubious ownership") || !strings.Contains(stop.Stderr, advice) || strings.Contains(stop.Stderr, ".gitignore") {
		t.Fatalf("stop: %+v", stop)
	}
}

func TestStopWithoutVerifiedGitStatusHoldsOnce(t *testing.T) {
	repo := claimStopRepo(t)
	startAndEdit(t, repo, func() { unreadableDirectory(t, repo) })
	first := RunStop(repo, stopPayload(t, "s", nil))
	if first.ExitCode != 2 || !strings.Contains(first.Stderr, "Git status could not be verified") || !strings.Contains(first.Stderr, "database") {
		t.Fatalf("a Stop that cannot see the changes must hold and say why: %+v", first)
	}
	if second := RunStop(repo, stopPayload(t, "s", map[string]interface{}{"stop_hook_active": true})); second.ExitCode != 0 || second.Notice == "" {
		t.Fatalf("the next Stop must end with a notice: %+v", second)
	}
}

func mustResolveRoot(t *testing.T, repo string) string {
	t.Helper()
	root, err := ResolveRepoRoot(repo)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// A write the host reported needs no Git status to be judged.
func TestStopWithoutVerifiedGitStatusStillJudgesReportedWrites(t *testing.T) {
	repo := claimStopRepo(t)
	startAndEdit(t, repo, func() { unreadableDirectory(t, repo) })
	written := RunPostToolUse(repo, []byte(`{"session_id":"s","tool_name":"Edit","tool_input":{"file_path":"src/a.go"},"tool_response":{"success":true}}`))
	if written.ExitCode != 0 {
		t.Fatalf("post tool = %+v", written)
	}
	if stop := RunStop(repo, stopPayload(t, "s", nil)); !strings.Contains(stop.Stdout, "needs-claim") {
		t.Fatalf("the violation of a reported write is not named: %+v", stop)
	}
}
