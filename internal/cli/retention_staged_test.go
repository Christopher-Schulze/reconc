package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/commandproof"
	"reconc.dev/reconc/internal/repositoryignore"
	productruntime "reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

func TestStagedEvidenceSurvivesPressureThroughRealCommitHook(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("real POSIX pre-commit hook")
	}
	worker, err := stageDSHVerificationWorker(stagedCLITestDirectory)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	binary := filepath.Join(bin, "reconc")
	if err := os.Link(worker, binary); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(agentsession.StateRootEnv, t.TempDir())
	repo := makeCheckRepo(t, "rules:\n  - id: tests-required\n    kind: require_command_success\n    when_paths: ['src/**']\n    commands: ['go version']\n    mode: block\n    message: tests must pass\n")
	if err := os.WriteFile(filepath.Join(repo, repositoryignore.RelativePath), []byte(repositoryignore.Block()), 0o644); err != nil {
		t.Fatal(err)
	}
	initGitRepo(t, repo)
	gitCommand(t, repo, "add", ".")
	gitCommand(t, repo, "commit", "-qm", "initial")
	if err := os.MkdirAll(filepath.Join(repo, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(repo, "src", "main.go")
	if err := os.WriteFile(candidate, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommand(t, repo, "add", "src/main.go")
	state, err := agentsession.InitializeSessionState(repo, "pressure-session")
	if err != nil {
		t.Fatal(err)
	}
	report := &productruntime.CheckReport{RepoRoot: state.RepoRoot, Summary: strings.Repeat("synthetic history ", 1<<20)}
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(state.ReportPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state.ReportPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		command := exec.CommandContext(t.Context(), binary, args...)
		output, err := command.CombinedOutput()
		return string(output), err
	}
	for _, args := range [][]string{
		{"hook", "install", "git-pre-commit", repo},
		{"exec", repo, "--staged", "--", "go", "version"},
		{"ci", repo, "--staged"},
	} {
		if output, err := run(args...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, output)
		}
	}
	proofs, err := commandproof.LoadCurrentSuccesses(repo, time.Now())
	if err != nil || len(proofs) != 1 {
		t.Fatalf("fresh staged proof missing: %+v %v", proofs, err)
	}
	if output, err := run("prune", repo, "--json"); err == nil || !strings.Contains(output, "protected state uses") {
		t.Fatalf("protected budget pressure was not reported: %v\n%s", err, output)
	}
	if output, err := run("ci", repo, "--staged"); err != nil {
		t.Fatalf("CI after cleanup: %v\n%s", err, output)
	}
	if err := os.WriteFile(candidate, []byte("package main\n// changed candidate\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommand(t, repo, "add", "src/main.go")
	if output, err := run("ci", repo, "--staged"); err == nil || !strings.Contains(output, "tests-required") {
		t.Fatalf("changed index reused the old success: %v\n%s", err, output)
	}
	commit := exec.CommandContext(t.Context(), "git", "commit", "-qm", "must be blocked")
	commit.Dir = repo
	if output, err := commit.CombinedOutput(); err == nil || !bytes.Contains(output, []byte("tests-required")) {
		t.Fatalf("real hook accepted stale proof: %v\n%s", err, output)
	}
	if output, err := run("exec", repo, "--staged", "--", "go", "version"); err != nil {
		t.Fatalf("refresh proof: %v\n%s", err, output)
	}
	gitCommand(t, repo, "commit", "-qm", "verified candidate")
	proofs, err = commandproof.LoadCurrentSuccesses(repo, time.Now())
	if err != nil || len(proofs) != 0 {
		t.Fatalf("commit change did not invalidate prior receipts: %+v %v", proofs, err)
	}
}

func TestSessionBriefingAcceptsLargeSupportedReport(t *testing.T) {
	t.Setenv(agentsession.StateRootEnv, t.TempDir())
	repo := makeCheckRepo(t, "rules: []\n")
	state, err := agentsession.InitializeSessionState(repo, "large-report")
	if err != nil {
		t.Fatal(err)
	}
	report := &productruntime.CheckReport{RepoRoot: state.RepoRoot, Summary: strings.Repeat("history ", 1<<18)}
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(state.ReportPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state.ReportPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"session-briefing", repo, "--json"}, "test", &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	var briefing struct {
		Status string `json:"policy_report_status"`
		Error  string `json:"policy_report_error"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &briefing); err != nil {
		t.Fatal(err)
	}
	if briefing.Status != string(agentsession.SessionReportHistorical) || briefing.Error != "" {
		t.Fatalf("supported report became unavailable: %+v", briefing)
	}
	if stdout.Len() > 2000 {
		t.Fatalf("briefing expanded the saved history: %d bytes", stdout.Len())
	}
}
