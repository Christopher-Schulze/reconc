package cli

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/commandproof"
	"reconc.dev/reconc/internal/repositoryignore"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

func TestExecStagedProofSatisfiesCIWithoutToolHook(t *testing.T) {
	repo := makeCheckRepo(t,
		"rules:\n  - id: tests-must-pass\n    kind: require_command_success\n    when_paths: ['src/**']\n    commands: ['go version']\n    mode: block\n    message: tests must pass\n")
	initGitRepo(t, repo)
	commitManagedIgnore(t, repo)
	gitCommand(t, repo, "add", "AGENTS.md", "policies")
	gitCommand(t, repo, "commit", "-m", "initial")
	if err := os.MkdirAll(filepath.Join(repo, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "src", "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommand(t, repo, "add", "src/main.go")
	t.Setenv(agentsession.StateRootEnv, filepath.Join(t.TempDir(), "state"))
	if _, err := startTestSession(repo, "staged-success"); err != nil {
		t.Fatalf("session start: %v", err)
	}

	var stdout, stderr bytes.Buffer
	if err := Run([]string{"exec", repo, "--staged", "--", "go", "version"}, "0.8.5-test", &stdout, &stderr); err != nil {
		t.Fatalf("exec staged: %v\nstdout=%s\nstderr=%s", err, stdout.String(), stderr.String())
	}
	evidence, err := agentsession.ActiveEvidence(repo)
	if err != nil || len(evidence.CommandResults) != 1 || evidence.CommandResults[0].Outcome != "success" {
		t.Fatalf("staged success evidence = %+v, err=%v", evidence.CommandResults, err)
	}
	proofs, err := commandproof.LoadCurrentSuccesses(repo, time.Now())
	if err != nil || len(proofs) != 1 {
		t.Fatalf("published command proofs = %+v, err=%v", proofs, err)
	}
	stdout.Reset()
	stderr.Reset()
	if err := Run([]string{"ci", repo, "--staged"}, "0.8.5-test", &stdout, &stderr); err != nil {
		t.Fatalf("ci did not accept staged command proof: %v\nstdout=%s\nstderr=%s", err, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String(), "tests-must-pass") {
		t.Fatalf("command proof did not satisfy policy:\n%s", stdout.String())
	}
}

func TestCIStagedRejectsExplicitCommandOutcomeFlags(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "success after staged", args: []string{"ci", "--staged", "--command-success", "go version"}},
		{name: "failure before staged", args: []string{"ci", "--command-failure", "go version", "--staged"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := Run(test.args, "0.8.5-test", &stdout, &stderr)
			if ExitCode(err) != 1 || !strings.Contains(err.Error(), "reconc exec --staged") {
				t.Fatalf("staged CI accepted explicit command outcome: err=%v", err)
			}
		})
	}
}

func TestCIHelpExplainsStagedCommandEvidenceBoundary(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"ci", "--help"}, "0.8.5-test", &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "--staged rejects explicit command outcome flags") {
		t.Fatalf("CI help omitted staged evidence boundary:\n%s", stdout.String())
	}
}

func TestExecProofDoesNotSurviveIndexChange(t *testing.T) {
	repo := makeCheckRepo(t,
		"rules:\n  - id: tests-must-pass\n    kind: require_command_success\n    when_paths: ['src/**']\n    commands: ['go version']\n    mode: block\n    message: tests must pass\n")
	initGitRepo(t, repo)
	commitManagedIgnore(t, repo)
	gitCommand(t, repo, "add", "AGENTS.md", "policies")
	gitCommand(t, repo, "commit", "-m", "initial")
	if err := os.MkdirAll(filepath.Join(repo, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "src", "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommand(t, repo, "add", "src/main.go")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"exec", repo, "--staged", "--", "go", "version"}, "0.8.5-test", &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "src", "other.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommand(t, repo, "add", "src/other.go")
	stdout.Reset()
	stderr.Reset()
	err := Run([]string{"ci", repo, "--staged"}, "0.8.5-test", &stdout, &stderr)
	if ExitCode(err) != 2 || !strings.Contains(stdout.String(), "tests-must-pass") {
		t.Fatalf("changed index accepted stale proof: err=%v\n%s", err, stdout.String())
	}
}

func TestExecRejectsSuccessfulCommandThatChangesIndex(t *testing.T) {
	repo := makeCheckRepo(t, "rules: []\n")
	initGitRepo(t, repo)
	commitManagedIgnore(t, repo)
	gitCommand(t, repo, "add", "AGENTS.md", "policies")
	gitCommand(t, repo, "commit", "-m", "initial")
	if err := os.MkdirAll(filepath.Join(repo, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "src", "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommand(t, repo, "add", "src/main.go")
	t.Setenv(agentsession.StateRootEnv, filepath.Join(t.TempDir(), "state"))
	if _, err := startTestSession(repo, "staged-dirty"); err != nil {
		t.Fatalf("session start: %v", err)
	}
	var stdout, stderr bytes.Buffer
	err := Run([]string{"exec", repo, "--staged", "--", "git", "reset", "HEAD", "--", "src/main.go"}, "0.8.5-test", &stdout, &stderr)
	if ExitCode(err) != 1 || !strings.Contains(err.Error(), "staged postcondition") {
		t.Fatalf("index-mutating command accepted: err=%v\nstdout=%s\nstderr=%s", err, stdout.String(), stderr.String())
	}
	evidence, evidenceErr := agentsession.ActiveEvidence(repo)
	if evidenceErr != nil || len(evidence.CommandResults) != 1 || evidence.CommandResults[0].Outcome != "failure" {
		t.Fatalf("dirty staged command evidence = %+v, err=%v", evidence.CommandResults, evidenceErr)
	}
}

func TestExecStagedFailurePublishesNoProof(t *testing.T) {
	repo := makeCheckRepo(t, "rules: []\n")
	initGitRepo(t, repo)
	commitManagedIgnore(t, repo)
	gitCommand(t, repo, "add", "AGENTS.md", "policies")
	gitCommand(t, repo, "commit", "-m", "initial")
	if err := os.WriteFile(filepath.Join(repo, "candidate.txt"), []byte("candidate\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommand(t, repo, "add", "candidate.txt")
	t.Setenv(agentsession.StateRootEnv, filepath.Join(t.TempDir(), "state"))
	if _, err := startTestSession(repo, "staged-failure"); err != nil {
		t.Fatalf("session start: %v", err)
	}

	var stdout, stderr bytes.Buffer
	err := Run([]string{"exec", repo, "--staged", "--shell", "--", "exit 7"}, "0.8.5-test", &stdout, &stderr)
	if ExitCode(err) != 7 {
		t.Fatalf("exit code = %d, want 7; err=%v", ExitCode(err), err)
	}
	proofs, loadErr := commandproof.LoadCurrentSuccesses(repo, time.Now())
	if loadErr != nil || len(proofs) != 0 {
		t.Fatalf("failed command published proofs = %+v, err=%v", proofs, loadErr)
	}
	evidence, evidenceErr := agentsession.ActiveEvidence(repo)
	if evidenceErr != nil || len(evidence.CommandResults) != 1 || evidence.CommandResults[0].Outcome != "failure" {
		t.Fatalf("failed staged command evidence = %+v, err=%v", evidence.CommandResults, evidenceErr)
	}
}

func TestExecStagedFailsWhenActiveSessionEvidenceCannotBeRecorded(t *testing.T) {
	repo := makeCheckRepo(t, "rules: []\n")
	initGitRepo(t, repo)
	commitManagedIgnore(t, repo)
	gitCommand(t, repo, "add", "AGENTS.md", "policies")
	gitCommand(t, repo, "commit", "-m", "initial")
	t.Setenv(agentsession.StateRootEnv, filepath.Join(t.TempDir(), "state"))
	state, err := startTestSession(repo, "staged-overflow")
	if err != nil {
		t.Fatal(err)
	}
	state.EvidenceOverflow = true
	state.EvidenceOverflowReason = "commands"
	state.EvidenceOverflowLimit = "byte_budget"
	if err := saveTestSession(state); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	err = Run([]string{"exec", repo, "--staged", "--", "go", "version"}, "0.9.1-test", &stdout, &stderr)
	if ExitCode(err) != 1 || !strings.Contains(err.Error(), "record active-session evidence") {
		t.Fatalf("unrecorded staged success must fail closed: %v", err)
	}
	proofs, proofErr := commandproof.LoadCurrentSuccesses(repo, time.Now())
	if proofErr != nil || len(proofs) != 0 {
		t.Fatalf("unrecorded staged success published proof = %+v, err=%v", proofs, proofErr)
	}
}

func TestExecPropagatesRealShellExitCode(t *testing.T) {
	repo := makeCheckRepo(t, "rules: []\n")
	var stdout, stderr bytes.Buffer
	err := Run([]string{"exec", repo, "--shell", "--", "exit 7"}, "0.8.5-test", &stdout, &stderr)
	if ExitCode(err) != 7 {
		t.Fatalf("exit code = %d, want 7; err=%v", ExitCode(err), err)
	}
}

func TestExecFailsClosedWhenActiveSessionEvidenceCannotBeRecorded(t *testing.T) {
	t.Setenv(agentsession.StateRootEnv, filepath.Join(t.TempDir(), "state"))
	repo := makeCheckRepo(t, "rules: []\n")
	state, err := startTestSession(repo, "exec-overflow")
	if err != nil {
		t.Fatal(err)
	}
	state.EvidenceOverflow = true
	state.EvidenceOverflowReason = "commands"
	state.EvidenceOverflowLimit = "byte_budget"
	if err := saveTestSession(state); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	err = Run([]string{"exec", repo, "--", "go", "version"}, "0.9.1-test", &stdout, &stderr)
	if ExitCode(err) != 1 || !strings.Contains(err.Error(), "record active-session evidence") {
		t.Fatalf("unrecorded successful command must fail closed: %v", err)
	}
}

func TestExecHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"exec", "--help"}, "0.8.5-test", &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"Usage: reconc exec", "--staged", "--shell"} {
		if !strings.Contains(stdout.String(), expected) {
			t.Fatalf("exec help missing %q:\n%s", expected, stdout.String())
		}
	}
}

func TestRenderDirectCommandPreservesPolicyString(t *testing.T) {
	got := renderDirectCommand([]string{"codebase/scripts/tests/run-root-tests.sh", "build", "two words", "it's"})
	want := `codebase/scripts/tests/run-root-tests.sh build 'two words' 'it'"'"'s'`
	if got != want {
		t.Fatalf("rendered command = %q, want %q", got, want)
	}
}

func gitCommand(t *testing.T, repo string, args ...string) {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = repo
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
}

// Every write-tree takes index.lock, so staged evaluation must not spawn Git
// for values it can obtain otherwise; the budgets pin the measured counts.
func TestStagedEvaluationGitSpawnBudget(t *testing.T) {
	repo := makeCheckRepo(t,
		"rules:\n  - id: tests-must-pass\n    kind: require_command_success\n    when_paths: ['src/**']\n    commands: ['true']\n    mode: block\n    message: tests must pass\n")
	initGitRepo(t, repo)
	commitManagedIgnore(t, repo)
	gitCommand(t, repo, "add", "AGENTS.md", "policies")
	gitCommand(t, repo, "commit", "-m", "initial")
	if err := os.MkdirAll(filepath.Join(repo, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "src", "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommand(t, repo, "add", "src/main.go")
	t.Setenv(agentsession.StateRootEnv, filepath.Join(t.TempDir(), "state"))
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	shim := t.TempDir()
	argv := filepath.Join(shim, "argv.log")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %s\nexec %s \"$@\"\n", quoteCommandArgument(argv), quoteCommandArgument(git))
	if err := os.WriteFile(filepath.Join(shim, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, step := range []struct {
		name                    string
		args                    []string
		wantExit                int
		maxSpawns, maxWriteTree int
	}{
		{name: "ci without proofs", args: []string{"ci", repo, "--staged"}, wantExit: 2, maxSpawns: 8, maxWriteTree: 0},
		{name: "exec", args: []string{"exec", repo, "--staged", "--", "true"}, maxSpawns: 21, maxWriteTree: 5},
		{name: "ci with a proof", args: []string{"ci", repo, "--staged"}, maxSpawns: 20, maxWriteTree: 4},
	} {
		if err := os.Remove(argv); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		if code := ExitCode(Run(step.args, "test", &stdout, &stderr)); code != step.wantExit {
			t.Fatalf("%s: exit %d, want %d: stdout=%s stderr=%s", step.name, code, step.wantExit, &stdout, &stderr)
		}
		body, err := os.ReadFile(argv)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(body)), "\n")
		writeTrees := 0
		for _, line := range lines {
			if strings.Contains(" "+line+" ", " write-tree ") {
				writeTrees++
			}
		}
		if len(lines) > step.maxSpawns || writeTrees > step.maxWriteTree {
			t.Fatalf("%s spawned Git %d times with %d write-tree calls; budget %d and %d:\n%s",
				step.name, len(lines), writeTrees, step.maxSpawns, step.maxWriteTree, body)
		}
	}
}

// commitManagedIgnore stages the ignore rules reconc init writes, so the hook
// runtime files of a session never count as untracked changes.
func commitManagedIgnore(t *testing.T, repo string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, repositoryignore.RelativePath), []byte(repositoryignore.Body()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommand(t, repo, "add", repositoryignore.RelativePath, ".reconc")
}
