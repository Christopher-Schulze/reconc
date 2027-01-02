package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/buildprovenance"
	"reconc.dev/reconc/internal/agentguide"
	"reconc.dev/reconc/internal/commandmeta"
	"reconc.dev/reconc/internal/compiler"
	"reconc.dev/reconc/internal/manpage"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/runtime/agentsession"
	"reconc.dev/reconc/internal/testtemp"
)

func TestRunEmptyArgvPrintsUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run(nil, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stdout.String(), "Repository Control Compiler") {
		t.Errorf("usage banner missing; got: %s", stdout.String())
	}
}

func TestRunVersionFlag(t *testing.T) {
	for _, flag := range []string{"--version", "-V"} {
		t.Run(flag, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := Run([]string{flag}, "0.1.0-test", &stdout, &stderr)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			want := "reconc 0.1.0-test\n"
			if stdout.String() != want {
				t.Errorf("got %q, want %q", stdout.String(), want)
			}
		})
	}
}

func TestRunHelpFlag(t *testing.T) {
	for _, flag := range []string{"--help", "-h", "help"} {
		t.Run(flag, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := Run([]string{flag}, "0.1.0-test", &stdout, &stderr)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			out := stdout.String()
			for _, want := range []string{"init", "status", "next", "done", "exec", "doctor", "reconc help --all"} {
				if !strings.Contains(out, want) {
					t.Errorf("help output missing %q; got:\n%s", want, out)
				}
			}
		})
	}
}

func TestRunUnknownSubcommandReturnsCLIError(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"definitely-not-a-real-subcommand"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for unimplemented subcommand")
	}
	if code := ExitCode(err); code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}
	if !strings.Contains(err.Error(), "unknown subcommand") || !strings.Contains(err.Error(), "`reconc help --all`") {
		t.Errorf("error message should identify the unknown command and recovery; got: %s", err.Error())
	}
}

func TestRunUnknownSubcommandSuggestsNearestCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"chekc"}, "0.1.0-test", &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), `did you mean "check"?`) {
		t.Fatalf("expected typo suggestion for check, got %v", err)
	}
}

func TestExitCodeNilError(t *testing.T) {
	if code := ExitCode(nil); code != 0 {
		t.Errorf("nil error should map to exit 0, got %d", code)
	}
}

func TestExitCodeCLIError(t *testing.T) {
	err := &CLIError{ExitCode: 2, Message: "blocking violation"}
	if code := ExitCode(err); code != 2 {
		t.Errorf("CLIError with ExitCode 2 should map to 2, got %d", code)
	}
}

func TestExitCodeGenericError(t *testing.T) {
	err := &genericError{msg: "oops"}
	if code := ExitCode(err); code != 1 {
		t.Errorf("generic error should map to exit 1, got %d", code)
	}
}

type genericError struct{ msg string }

func (e *genericError) Error() string { return e.msg }

func TestRunDoctorOnEmptyDirectory(t *testing.T) {
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	err := Run([]string{"doctor", repo}, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	out := stdout.String()
	if !strings.Contains(out, "discovered:  false") {
		t.Errorf("expected discovered:false in output, got: %s", out)
	}
}

func TestRunDoctorOnDiscoveredRepo(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# agents\n"), 0o644); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}

	var stdout, stderr bytes.Buffer
	err := Run([]string{"doctor", repo}, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	out := stdout.String()
	if !strings.Contains(out, "discovered:  true") {
		t.Errorf("expected discovered:true in output, got: %s", out)
	}
	if !strings.Contains(out, "entry file:  AGENTS.md") {
		t.Errorf("expected entry file AGENTS.md, got: %s", out)
	}
}

func TestRunDoctorJSONOutput(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "start.md"), []byte("# start\n"), 0o644); err != nil {
		t.Fatalf("write start.md: %v", err)
	}

	var stdout, stderr bytes.Buffer
	err := Run([]string{"doctor", repo, "--json"}, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("output should be valid JSON: %v\n%s", err, stdout.String())
	}
	if payload["discovered"] != true {
		t.Errorf("expected discovered=true in JSON, got %v", payload["discovered"])
	}
}

func TestRunDoctorHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"doctor", "--help"}, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stdout.String(), "Usage: reconc doctor") {
		t.Errorf("expected usage line for doctor, got: %s", stdout.String())
	}
}

func TestRunDoctorUnknownFlag(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"doctor", "--nope"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected CLIError for unknown flag")
	}
	if code := ExitCode(err); code != 1 {
		t.Errorf("expected exit 1, got %d", code)
	}
}

func TestRunDoctorMissingPath(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"doctor", "/no/such/path/for/reconc"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected CLIError for missing repo path")
	}
}

func TestRunCompileWritesLockfile(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# project\n"), 0o644); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "policies"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "policies", "rules.yml"),
		[]byte("rules:\n  - id: r1\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: x\n"), 0o644); err != nil {
		t.Fatalf("write rules: %v", err)
	}

	var stdout, stderr bytes.Buffer
	err := Run([]string{"compile", repo}, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Compiled 1 rules") {
		t.Errorf("expected compile success line, got: %s", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(repo, ".reconc", "policy.lock.json")); err != nil {
		t.Errorf("expected lockfile to exist: %v", err)
	}
}

func TestRunCompileJSONOutput(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# project\n"), 0o644); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}

	var stdout, stderr bytes.Buffer
	err := Run([]string{"compile", repo, "--json"}, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("output should be valid JSON: %v\n%s", err, stdout.String())
	}
	if payload["compiler_version"] != "0.1.0-test" {
		t.Errorf("expected compiler_version 0.1.0-test, got %v", payload["compiler_version"])
	}
}

func TestRunRefreshExplicitlyCompilesPolicy(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# project\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if err := Run([]string{"refresh", repo, "--json"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".reconc", "policy.lock.json")); err != nil {
		t.Fatalf("refresh must publish the lockfile: %v", err)
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("refresh JSON: %v", err)
	}
	if payload["compiler_version"] != "0.1.0-test" {
		t.Fatalf("unexpected compiler version: %v", payload["compiler_version"])
	}

	stdout.Reset()
	if err := Run([]string{"refresh", "--help"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("refresh help: %v", err)
	}
	if !strings.Contains(stdout.String(), "Usage: reconc refresh") {
		t.Fatalf("refresh help missing usage: %s", stdout.String())
	}
}

func TestRunCompileFailsOnInvalidRule(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	_ = os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# project\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(repo, "policies"), 0o755)
	_ = os.WriteFile(filepath.Join(repo, "policies", "bad.yml"),
		[]byte("rules:\n  - id: x\n    kind: explode\n    paths: ['x']\n    mode: warn\n    message: x\n"), 0o644)

	var stdout, stderr bytes.Buffer
	err := Run([]string{"compile", repo}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected CLIError for invalid rule")
	}
	if code := ExitCode(err); code != 1 {
		t.Errorf("expected exit 1 for runtime error, got %d", code)
	}
}

func TestRunCompileHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"compile", "--help"}, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stdout.String(), "Usage: reconc compile") {
		t.Errorf("expected usage line for compile, got: %s", stdout.String())
	}
}

func TestRunCompileUnknownFlag(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"compile", "--bogus"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected CLIError for unknown flag")
	}
}

// makeCheckRepo creates a compiled repo + returns its path. Used by
// reconc check tests.
func makeCheckRepo(t *testing.T, rulesYAML string) string {
	t.Helper()
	t.Setenv("RECONC_HOME", testtemp.Dir(t))
	repo := testtemp.Dir(t)
	fillCheckRepo(t, repo, rulesYAML)
	return repo
}

func fillCheckRepo(t *testing.T, repo, rulesYAML string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# test\n"), 0o644); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "policies"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "policies", "rules.yml"), []byte(rulesYAML), 0o644); err != nil {
		t.Fatalf("write rules: %v", err)
	}
	// Compile via the CLI itself so all paths use the same code path.
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"compile", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("compile via CLI: %v\nstderr: %s", err, stderr.String())
	}
}

func runCommandWithOutputFile(t *testing.T, version string, argv []string) (string, string) {
	t.Helper()
	outputPath := filepath.Join(t.TempDir(), "nested", "report.out")
	var stdout, stderr bytes.Buffer
	argvWithOutput := append(append([]string{}, argv...), "--output", outputPath)
	if err := Run(argvWithOutput, version, &stdout, &stderr); err != nil {
		t.Fatalf("run %v: %v\nstderr: %s", argvWithOutput, err, stderr.String())
	}
	data, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("read output file %s: %v", outputPath, err)
	}
	if len(data) == 0 {
		t.Fatalf("output file %s is empty", outputPath)
	}
	if stdout.String() != string(data) {
		t.Fatalf("stdout/file mismatch\nstdout:\n%s\nfile:\n%s", stdout.String(), string(data))
	}
	return stdout.String(), string(data)
}

func initGitRepo(t *testing.T, repo string) {
	t.Helper()
	for _, args := range [][]string{
		{"init"},
		{"config", "user.name", "reconc-test"},
		{"config", "user.email", "reconc-test@example.com"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
}

func approxTokens(s string) int {
	if strings.TrimSpace(s) == "" {
		return 0
	}
	return (len(s) + 3) / 4
}

func TestRunCheckPassesWithNoEvidence(t *testing.T) {
	repo := makeCheckRepo(t,
		"rules:\n  - id: deny-gen\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")

	var stdout, stderr bytes.Buffer
	err := Run([]string{"check", repo}, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Decision:  pass") {
		t.Errorf("expected Decision:  pass in output, got: %s", stdout.String())
	}
}

func TestRunCheckBlocksOnDenyWriteWithExit2(t *testing.T) {
	repo := makeCheckRepo(t,
		"rules:\n  - id: deny-gen\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")

	var stdout, stderr bytes.Buffer
	err := Run([]string{"check", repo, "--write", "gen/output.go"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected CLIError for blocking violation")
	}
	if code := ExitCode(err); code != 2 {
		t.Errorf("expected exit code 2 for blocking violation, got %d", code)
	}
	if !strings.Contains(stdout.String(), "Decision:  block") {
		t.Errorf("expected Decision:  block in output, got: %s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "deny-gen") {
		t.Errorf("expected rule id in output, got: %s", stdout.String())
	}
}

func TestRunCheckJSONOutput(t *testing.T) {
	repo := makeCheckRepo(t,
		"rules:\n  - id: deny-gen\n    kind: deny_write\n    paths: ['gen/**']\n    mode: warn\n    message: m\n")

	var stdout, stderr bytes.Buffer
	err := Run([]string{"check", repo, "--write", "gen/output.go", "--json"}, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("output should be valid JSON: %v\n%s", err, stdout.String())
	}
	if payload["decision"] != "warn" {
		t.Errorf("expected decision=warn, got %v", payload["decision"])
	}
}

func TestRunCheckCombinesMultipleEvidence(t *testing.T) {
	repo := makeCheckRepo(t,
		"rules:\n  - id: ci-green\n    kind: require_claim\n    when_paths: ['src/**']\n    claims: ['ci-green']\n    mode: block\n    message: m\n")

	// Without claim -> block.
	var stdout, stderr bytes.Buffer
	err := Run([]string{"check", repo, "--write", "src/main.go"}, "0.1.0-test", &stdout, &stderr)
	if ExitCode(err) != 2 {
		t.Errorf("expected exit 2 without claim, got %d", ExitCode(err))
	}

	// With claim -> pass.
	stdout.Reset()
	stderr.Reset()
	err = Run([]string{"check", repo, "--write", "src/main.go", "--claim", "ci-green"}, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Errorf("expected pass with claim, got error: %v", err)
	}
}

func TestRunCheckCommandSuccessFlag(t *testing.T) {
	repo := makeCheckRepo(t,
		"rules:\n  - id: tests-must-pass\n    kind: require_command_success\n    when_paths: ['src/**']\n    commands: ['go test']\n    mode: block\n    message: m\n")

	// Command but not marked success -> block.
	var stdout, stderr bytes.Buffer
	err := Run([]string{"check", repo, "--write", "src/main.go", "--command", "go test"}, "0.1.0-test", &stdout, &stderr)
	if ExitCode(err) != 2 {
		t.Errorf("expected exit 2, got %d", ExitCode(err))
	}

	// --command-success -> pass.
	stdout.Reset()
	stderr.Reset()
	err = Run([]string{"check", repo, "--write", "src/main.go", "--command-success", "go test"}, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Errorf("expected pass with command-success, got error: %v", err)
	}
}

func TestRunCheckHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"check", "--help"}, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stdout.String(), "Usage: reconc check") {
		t.Errorf("expected usage line, got: %s", stdout.String())
	}
}

func TestRunCheckUnknownFlag(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"check", ".", "--bogus"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected CLIError for unknown flag")
	}
}

func TestRunCheckFlagWithoutValue(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"check", ".", "--write"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected CLIError for --write without value")
	}
}

// --- reconc assert tests ---

func makeAssertRepo(t *testing.T, rulesYAML string) string {
	t.Helper()
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# t\n"), 0o644); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "policies"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "policies", "rules.yml"), []byte(rulesYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"compile", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("compile via CLI: %v\nstderr: %s", err, stderr.String())
	}
	return repo
}

func TestRunAssertMissingRuleID(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"assert"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for missing rule-id")
	}
}

func TestRunAssertHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"assert", "--help"}, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stdout.String(), "Usage: reconc assert") {
		t.Errorf("expected usage line, got: %s", stdout.String())
	}
}

func TestRunAssertRuleNotFound(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	var stdout, stderr bytes.Buffer
	err := Run([]string{"assert", "nonexistent", repo}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for missing rule")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("expected 'not found' in error, got: %v", err)
	}
}

func TestRunAssertSimpleRulePasses(t *testing.T) {
	// require_claim rule that we satisfy via --claim
	repo := makeAssertRepo(t,
		"rules:\n  - id: ci-gate\n    kind: require_claim\n    when_paths: ['src/**']\n    claims: ['ci-green']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	err := Run([]string{"assert", "ci-gate", repo, "--claim", "ci-green"}, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Fatalf("expected pass, got error: %v\nstdout: %s", err, stdout.String())
	}
	if !strings.Contains(stdout.String(), "Decision:  pass") {
		t.Errorf("expected pass decision, got: %s", stdout.String())
	}
}

func TestRunAssertSimpleRuleBlocksWithExit2(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: ci-gate\n    kind: require_claim\n    when_paths: ['src/**']\n    claims: ['ci-green']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	err := Run([]string{"assert", "ci-gate", repo}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected CLIError for blocking violation")
	}
	if code := ExitCode(err); code != 2 {
		t.Errorf("expected exit 2, got %d", code)
	}
}

func TestRunAssertWithVarSubstitutesTemplate(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: task-evidence\n    kind: require_evidence\n    when_paths: ['docs/todo/{task_id}.md']\n    evidence:\n      - file: 'docs/coverage/{task_id}.md'\n        must_exist: true\n    mode: block\n    message: m\n")
	// Create the coverage file for TODO-001 only
	if err := os.MkdirAll(filepath.Join(repo, "docs/coverage"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "docs/coverage/TODO-001.md"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	// TODO-001: passes (coverage exists)
	err := Run([]string{"assert", "task-evidence", repo, "--var", "task_id=TODO-001"}, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Errorf("expected pass for TODO-001, got error: %v\nstdout: %s", err, stdout.String())
	}

	// TODO-002: blocks (no coverage file)
	stdout.Reset()
	stderr.Reset()
	err = Run([]string{"assert", "task-evidence", repo, "--var", "task_id=TODO-002"}, "0.1.0-test", &stdout, &stderr)
	if ExitCode(err) != 2 {
		t.Errorf("expected exit 2 for TODO-002, got %d\nstdout: %s", ExitCode(err), stdout.String())
	}
}

func TestRunAssertVarsOutputIsDeterministic(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: r\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	// Pass vars in non-alphabetical order; the rendered Vars line must
	// still be sorted so repeated runs produce identical output.
	var stdout, stderr bytes.Buffer
	err := Run([]string{"assert", "r", repo, "--var", "zeta=1", "--var", "alpha=2", "--var", "mid=3"}, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Fatalf("expected pass, got error: %v\nstdout: %s", err, stdout.String())
	}
	want := "Vars:      alpha=2, mid=3, zeta=1\n"
	if !strings.Contains(stdout.String(), want) {
		t.Fatalf("expected sorted Vars line %q in output:\n%s", want, stdout.String())
	}
}

func TestRunAssertJSONOutput(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: r\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	err := Run([]string{"assert", "r", repo, "--json", "--write", "gen/x.go"}, "0.1.0-test", &stdout, &stderr)
	if ExitCode(err) != 2 {
		t.Errorf("expected exit 2, got %d", ExitCode(err))
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("output should be valid JSON: %v\n%s", err, stdout.String())
	}
	if payload["decision"] != "block" {
		t.Errorf("expected decision=block, got %v", payload["decision"])
	}
}

func TestRunAssertVarBadFormat(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: r\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	var stdout, stderr bytes.Buffer
	err := Run([]string{"assert", "r", repo, "--var", "no-equals"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for malformed --var")
	}
}

func TestRunAssertOnlyEvaluatesRequestedRule(t *testing.T) {
	// Two rules: r1 would block on src/**, r2 would block on gen/**.
	// Asserting r1 with --write src/main.go shouldn't trip r2 even
	// though r2 is also in the lockfile.
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['src/**']\n    mode: warn\n    message: m\n  - id: r2\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	err := Run([]string{"assert", "r1", repo, "--write", "src/main.go"}, "0.1.0-test", &stdout, &stderr)
	if err != nil {
		t.Errorf("r1 is warn-mode so should not block; got: %v", err)
	}
	if !strings.Contains(stdout.String(), "Decision:  warn") {
		t.Errorf("expected warn decision, got: %s", stdout.String())
	}
	// r2 should not appear in violations
	if strings.Contains(stdout.String(), "r2") {
		t.Errorf("r2 should not appear when asserting only r1, got: %s", stdout.String())
	}
}

// --- Phase 5C: deep doctor -------------------------------------------

func TestRunDoctorDeepOnCompiledRepo(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"doctor", repo, "--deep"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("doctor --deep: %v", err)
	}
	out := stdout.String()
	for _, want := range []string{"hook runtime compatibility", "lockfile freshness", "audit log size", "rule conflicts"} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor --deep output missing %q; got:\n%s", want, out)
		}
	}
}

func TestRunDoctorDeepJSON(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"doctor", repo, "--deep", "--json"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("doctor --deep --json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("doctor --deep --json should produce valid JSON: %v\n%s", err, stdout.String())
	}
	if _, ok := payload["checks"]; !ok {
		t.Errorf("expected 'checks' field in JSON payload, got: %v", payload)
	}
}

// --- Phase 5C: why ---------------------------------------------------

func TestRunWhyPrintsRuleDetails(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: r-why\n    kind: deny_write\n    paths: ['src/**']\n    mode: block\n    message: 'hands off'\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"why", "r-why", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("why: %v\nstderr: %s", err, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{"r-why", "deny_write", "block", "hands off", "src/**"} {
		if !strings.Contains(out, want) {
			t.Errorf("why output missing %q; got:\n%s", want, out)
		}
	}
}

func TestRunWhyJSON(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: r-why-j\n    kind: deny_write\n    paths: ['src/**']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"why", "r-why-j", repo, "--json"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("why --json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("why --json should produce valid JSON: %v\n%s", err, stdout.String())
	}
	if payload["id"] != "r-why-j" {
		t.Errorf("expected id=r-why-j in payload, got: %v", payload)
	}
}

func TestRunWhyRuleNotFound(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: real-rule\n    kind: deny_write\n    paths: ['src/**']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	err := Run([]string{"why", "bogus-rule-id", repo}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for unknown rule-id")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("error should mention 'not found'; got: %v", err)
	}
}

func TestRunWhyMissingRuleID(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"why"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for missing rule-id")
	}
}

func TestRunWhyHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"why", "--help"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stdout.String(), "Usage: reconc why") {
		t.Errorf("expected usage line, got: %s", stdout.String())
	}
}

// --- Phase 5C: can ---------------------------------------------------

func TestRunCanWriteAllowed(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: r-deny-gen\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"can", "write", "src/app.go", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("can write (allowed) should exit 0, got: %v", err)
	}
	if !strings.Contains(stdout.String(), "yes") {
		t.Errorf("expected 'yes' in output, got: %s", stdout.String())
	}
}

// A write that a completion rule follows up is still allowed: the hook lets it
// through, and the tests run after it.
func TestRunCanWriteAsksOnlyWhatStopsTheWrite(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: tests\n    kind: require_command_success\n    when_paths: ['**/*.go']\n    commands: ['go test ./...']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"can", "write", "app.go", repo}, "0.1.0-test", &stdout, &stderr); err != nil || strings.TrimSpace(stdout.String()) != "yes" {
		t.Fatalf("can write = %q, %v", stdout.String(), err)
	}
}

// The hook refuses a write that needs a signed approval, so the answer is no.
func TestRunCanWriteNamesANeededApproval(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: authority\n    kind: require_claim\n    when_paths: ['policy/**']\n    claims: ['authority-change-approved']\n    mode: block\n    message: m\n"+
			"  - id: ordinary\n    kind: require_claim\n    when_paths: ['db/**']\n    claims: ['reviewed']\n    mode: block\n    message: m\n")
	for path, want := range map[string]string{"./policy/a.yml": "no: authority Ask the operator for a signed approval of this change.", "db/a.sql": "yes"} {
		var stdout, stderr bytes.Buffer
		err := Run([]string{"can", "write", path, repo}, "test", &stdout, &stderr)
		if strings.TrimSpace(stdout.String()) != want || (ExitCode(err) == 0) != (want == "yes") {
			t.Errorf("can write %s = %q, exit %d, want %q", path, stdout.String(), ExitCode(err), want)
		}
	}
}

func TestRunCanWriteBlocked(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: r-deny-gen\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: 'no gen writes'\n")
	var stdout, stderr bytes.Buffer
	err := Run([]string{"can", "write", "gen/x.go", repo}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected CLIError for blocked write")
	}
	if code := ExitCode(err); code != 2 {
		t.Errorf("blocked action should exit 2, got %d", code)
	}
	if !strings.Contains(stdout.String(), "no") {
		t.Errorf("expected 'no' in output, got: %s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "r-deny-gen") {
		t.Errorf("expected rule id in output, got: %s", stdout.String())
	}
}

func TestRunCanWriteJSON(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: r-deny-gen\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	err := Run([]string{"can", "write", "gen/x.go", repo, "--json"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected CLIError for blocked write")
	}
	var payload map[string]any
	if jerr := json.Unmarshal(stdout.Bytes(), &payload); jerr != nil {
		t.Fatalf("--json should produce valid JSON: %v\n%s", jerr, stdout.String())
	}
	if payload["yes"] != false {
		t.Errorf("expected yes=false, got: %v", payload)
	}
	if payload["decision"] != "block" {
		t.Errorf("expected decision=block, got: %v", payload)
	}
}

func TestRunCanUnsupportedAction(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['x']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	err := Run([]string{"can", "delete", "any.txt", repo}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for unsupported action")
	}
	if code := ExitCode(err); code != 1 {
		t.Errorf("unsupported action should exit 1, got %d", code)
	}
}

func TestRunCanMissingArgs(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"can"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for missing args")
	}
}

func TestRunCanHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"can", "--help"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stdout.String(), "Usage: reconc can") {
		t.Errorf("expected usage line, got: %s", stdout.String())
	}
}

// --- W15: adopt ------------------------------------------------------

func TestRunAdoptTextOutput(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"adopt", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("adopt: %v", err)
	}
	out := stdout.String()
	for _, want := range []string{"Detected", "go.mod", "adopt-go-test", "go test ./..."} {
		if !strings.Contains(out, want) {
			t.Errorf("adopt text output missing %q; got:\n%s", want, out)
		}
	}
}

func TestRunAdoptJSONOutput(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"adopt", repo, "--json"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("adopt --json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("adopt --json should produce valid JSON: %v\n%s", err, stdout.String())
	}
	if _, ok := payload["suggestions"]; !ok {
		t.Errorf("expected 'suggestions' in JSON, got: %v", payload)
	}
}

func TestRunAdoptYAMLOutput(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"adopt", repo, "--yaml"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("adopt --yaml: %v", err)
	}
	out := stdout.String()
	for _, want := range []string{"- id: adopt-go-test", "kind: require_command", "when_paths:"} {
		if !strings.Contains(out, want) {
			t.Errorf("adopt --yaml output missing %q; got:\n%s", want, out)
		}
	}
}

func TestRunAdoptApplyWritesConfig(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"adopt", repo, "--apply"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("adopt --apply: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(repo, ".reconc.yml"))
	if err != nil {
		t.Fatalf("read .reconc.yml: %v", err)
	}
	if !strings.Contains(string(data), "adopt-go-test") {
		t.Errorf(".reconc.yml missing adopted rule; got:\n%s", string(data))
	}
}

func TestRunAdoptMutuallyExclusiveFlags(t *testing.T) {
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	err := Run([]string{"adopt", repo, "--yaml", "--json"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for --yaml + --json combination")
	}
	if !strings.Contains(err.Error(), "mutually exclusive") {
		t.Errorf("expected mutually-exclusive error; got: %v", err)
	}
}

func TestRunAdoptUnknownFlag(t *testing.T) {
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	err := Run([]string{"adopt", repo, "--nope"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for unknown flag")
	}
}

func TestRunAdoptNonDirectory(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"adopt", "/definitely/not/a/real/path/for/reconc/adopt"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for non-directory")
	}
}

func TestRunAdoptHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"adopt", "--help"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stdout.String(), "Usage: reconc adopt") {
		t.Errorf("expected usage line, got: %s", stdout.String())
	}
}

// --- W11: agent-intro ------------------------------------------------

func TestRunAgentIntroCompactMarkdown(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"agent-intro"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("agent-intro: %v", err)
	}
	if got, want := stdout.String(), agentguide.Markdown(); got != want {
		t.Error("agent-intro did not return the embedded guide verbatim")
	}
}

func TestRunAgentIntroListSections(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"agent-intro", "--list-sections"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("agent-intro --list-sections: %v", err)
	}
	references := agentguide.SectionCatalog()
	if len(references) == 0 {
		t.Fatal("embedded guide has no sections")
	}
	var want strings.Builder
	for _, reference := range references {
		want.WriteString(reference.ID)
		want.WriteByte('\t')
		want.WriteString(reference.Title)
		want.WriteByte('\n')
	}
	if got := stdout.String(); got != want.String() {
		t.Errorf("--list-sections output differs from the embedded guide inventory")
	}
}

func TestRunAgentIntroSection(t *testing.T) {
	sections := agentguide.Sections()
	if len(sections) == 0 {
		t.Fatal("embedded guide has no sections")
	}
	section := sections[0]
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"agent-intro", "--section", section}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("agent-intro --section: %v", err)
	}
	want := agentguide.Section(section)
	if !strings.HasSuffix(want, "\n") {
		want += "\n"
	}
	if got := stdout.String(); got != want {
		t.Error("agent-intro section output differs from the selected embedded section")
	}
}

func TestRunAgentIntroSectionJSON(t *testing.T) {
	sections := agentguide.Sections()
	if len(sections) == 0 {
		t.Fatal("embedded guide has no sections")
	}
	section := sections[len(sections)-1]
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"agent-intro", "--section", section, "--json"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("agent-intro --section --json: %v", err)
	}
	var payload struct {
		Section string `json:"section"`
		Body    string `json:"body"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("--json should produce valid JSON: %v\n%s", err, stdout.String())
	}
	if payload.Section != section || payload.Body != agentguide.Section(section) {
		t.Error("agent-intro JSON did not preserve the selected section and body")
	}
}

func TestRunAgentIntroJSONExposesCompactReferences(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"agent-intro", "--json"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("agent-intro --json: %v", err)
	}
	var payload struct {
		Body       string                   `json:"body"`
		References []agentguide.SectionInfo `json:"references"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("--json should produce valid JSON: %v\n%s", err, stdout.String())
	}
	if payload.Body != agentguide.Markdown() || len(payload.Body) > agentguide.CoreByteBudget {
		t.Fatalf("default JSON body is not the compact guide: bytes=%d", len(payload.Body))
	}
	if len(payload.References) != len(agentguide.SectionCatalog()) {
		t.Fatalf("JSON references = %d, want %d", len(payload.References), len(agentguide.SectionCatalog()))
	}
}

func TestRunAgentIntroUnknownSection(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"agent-intro", "--section", "definitely-bogus"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for unknown section")
	}
	if !strings.Contains(err.Error(), "available:") || !strings.Contains(err.Error(), "platform-integration") {
		t.Fatalf("missing-section error lacks actionable stable IDs: %v", err)
	}
}

func TestRunAgentIntroUnknownFlag(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"agent-intro", "--nope"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for unknown flag")
	}
}

func TestRunAgentIntroHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"agent-intro", "--help"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stdout.String(), "Usage: reconc agent-intro") {
		t.Errorf("expected usage line, got: %s", stdout.String())
	}
}

// --- W32: rule conflict detection -----------------------------------

func makeConflictRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# t\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "policies"), 0o755); err != nil {
		t.Fatal(err)
	}
	rules := `rules:
  - id: dup-a
    kind: deny_write
    paths: ['gen/**']
    mode: block
    message: no
  - id: dup-b
    kind: deny_write
    paths: ['gen/**']
    mode: warn
    message: no
`
	if err := os.WriteFile(filepath.Join(repo, "policies", "rules.yml"), []byte(rules), 0o644); err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestRunCompileReportsConflicts(t *testing.T) {
	repo := makeConflictRepo(t)
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"compile", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("compile: %v", err)
	}
	out := stdout.String()
	if !strings.Contains(out, "Conflicts (1)") {
		t.Errorf("expected 'Conflicts (1)' line, got:\n%s", out)
	}
	if !strings.Contains(out, "duplicate_deny_write") {
		t.Errorf("expected conflict kind in output, got:\n%s", out)
	}
}

func TestRunCompileJSONIncludesConflicts(t *testing.T) {
	repo := makeConflictRepo(t)
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"compile", repo, "--json"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("compile --json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("compile --json should produce valid JSON: %v", err)
	}
	conflicts, _ := payload["conflicts"].([]any)
	if len(conflicts) != 1 {
		t.Errorf("expected 1 conflict in JSON, got %d: %v", len(conflicts), conflicts)
	}
}

func TestRunCompileStrictConflictsFails(t *testing.T) {
	repo := makeConflictRepo(t)
	var stdout, stderr bytes.Buffer
	err := Run([]string{"compile", repo, "--strict-conflicts"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected --strict-conflicts to surface a CLIError")
	}
	if code := ExitCode(err); code != 1 {
		t.Errorf("expected exit 1, got %d", code)
	}
	if !strings.Contains(err.Error(), "rule conflict") {
		t.Errorf("expected error to mention rule conflict, got: %v", err)
	}
}

// --- W31: rule deprecation ------------------------------------------

func TestRunCompileEmitsDeprecatedWarning(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# t\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "policies"), 0o755); err != nil {
		t.Fatal(err)
	}
	rules := `rules:
  - id: old
    kind: deny_write
    paths: ['x']
    mode: warn
    message: m
    deprecated: true
    deprecated_since: "2026-01-15"
    deprecated_replaced_by: new
  - id: new
    kind: deny_write
    paths: ['y']
    mode: warn
    message: m
`
	if err := os.WriteFile(filepath.Join(repo, "policies", "rules.yml"), []byte(rules), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"compile", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("compile: %v", err)
	}
	out := stdout.String()
	if !strings.Contains(out, "deprecated") {
		t.Errorf("expected deprecation warning in compile output, got:\n%s", out)
	}
	if !strings.Contains(out, "replaced by 'new'") {
		t.Errorf("expected replaced-by hint, got:\n%s", out)
	}
}

func TestRunWhyShowsDeprecationStatus(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# t\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "policies"), 0o755); err != nil {
		t.Fatal(err)
	}
	rules := `rules:
  - id: old
    kind: deny_write
    paths: ['x']
    mode: warn
    message: m
    deprecated: true
    deprecated_since: "2026-02-01"
    deprecated_reason: test-reason
`
	if err := os.WriteFile(filepath.Join(repo, "policies", "rules.yml"), []byte(rules), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	_ = Run([]string{"compile", repo}, "0.1.0-test", &stdout, &stderr)
	stdout.Reset()
	if err := Run([]string{"why", "old", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("why: %v", err)
	}
	out := stdout.String()
	if !strings.Contains(out, "Status:") {
		t.Errorf("expected Status line for deprecated rule, got:\n%s", out)
	}
	if !strings.Contains(out, "DEPRECATED") {
		t.Errorf("expected DEPRECATED label, got:\n%s", out)
	}
	if !strings.Contains(out, "test-reason") {
		t.Errorf("expected reason in Status, got:\n%s", out)
	}
}

// --- version subcommand ---------------------------------------------

func TestRunVersionSubcommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"version"}, "dev+test", &stdout, &stderr); err != nil {
		t.Fatalf("version: %v", err)
	}
	if !strings.Contains(stdout.String(), "reconc dev+test") {
		t.Errorf("expected version line, got: %s", stdout.String())
	}
}

func TestRunVersionJSON(t *testing.T) {
	originalRuntimeVersion := runtimeVersion
	originalBuildMarker := buildprovenance.BuildMarker
	t.Cleanup(func() {
		runtimeVersion = originalRuntimeVersion
		buildprovenance.BuildMarker = originalBuildMarker
	})
	runtimeVersion = func() string { return "go-test" }
	marker, err := buildprovenance.FormatMarker(buildprovenance.Provenance{
		Version: "0.2.0", GOOS: "testos", GOARCH: "testarch",
		SourceDigest: strings.Repeat("a", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	buildprovenance.BuildMarker = marker
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"version", "--json"}, "0.2.0", &stdout, &stderr); err != nil {
		t.Fatalf("version --json: %v", err)
	}
	want, err := os.ReadFile(cliSourceFile("testdata", "version-json.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stdout.Bytes(), want) {
		t.Fatalf("version JSON contract drifted:\ngot:\n%s\nwant:\n%s", stdout.Bytes(), want)
	}
	var payload map[string]string
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("expected JSON, got: %v\n%s", err, stdout.String())
	}
	if payload["version"] != "0.2.0" {
		t.Errorf("expected version=0.2.0, got %q", payload["version"])
	}
	if payload["binary"] != "reconc" {
		t.Errorf("expected binary=reconc, got %q", payload["binary"])
	}
	if payload["go_runtime"] == "" {
		t.Error("expected go_runtime to be populated")
	}
	if payload["provenance_format"] != "reconc-build-provenance-v1" {
		t.Errorf("expected provenance format, got %q", payload["provenance_format"])
	}
	if payload["source_digest"] == "" {
		t.Error("expected source_digest status to be populated")
	}
}

func TestRunVersionFlagStillWorks(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"--version"}, "0.2.0", &stdout, &stderr); err != nil {
		t.Fatalf("--version: %v", err)
	}
	if !strings.Contains(stdout.String(), "reconc 0.2.0") {
		t.Errorf("expected version line, got: %s", stdout.String())
	}
}

// --- manpage generator ----------------------------------------------

func TestRunManpageEmitsRoff(t *testing.T) {
	var stdout, stderr bytes.Buffer
	version := "version-sentinel-92"
	if err := Run([]string{"manpage"}, version, &stdout, &stderr); err != nil {
		t.Fatalf("manpage: %v", err)
	}
	var want bytes.Buffer
	if err := manpage.Render(&want, version); err != nil {
		t.Fatalf("render expected manpage: %v", err)
	}
	if got := stdout.String(); got != want.String() {
		t.Error("CLI manpage output differs from the renderer")
	}
}

func TestRunManpageHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"manpage", "--help"}, "0.2.0", &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "Usage: reconc manpage") {
		t.Errorf("expected usage banner, got: %s", stdout.String())
	}
}

func TestRunManpageRejectsUnknownFlag(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"manpage", "--section", "5"}, "0.2.0", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for unknown flag")
	}
}

// --- shell completion ------------------------------------------------

func TestRunCompletionMissingShell(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"completion"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for missing shell argument")
	}
}

func TestRunCompletionBash(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"completion", "bash"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("completion bash: %v", err)
	}
	if !strings.Contains(stdout.String(), "complete -F _reconc") {
		t.Errorf("bash output missing complete directive, got:\n%s", stdout.String()[:200])
	}
}

func TestRunCompletionZsh(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"completion", "zsh"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("completion zsh: %v", err)
	}
	if !strings.Contains(stdout.String(), "#compdef reconc") {
		t.Errorf("zsh output missing compdef directive, got:\n%s", stdout.String()[:200])
	}
}

func TestRunCompletionFish(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"completion", "fish"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("completion fish: %v", err)
	}
	if !strings.Contains(stdout.String(), "complete -c reconc") {
		t.Errorf("fish output missing complete directive, got:\n%s", stdout.String()[:200])
	}
}

func TestRunCompletionUnknownShell(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"completion", "pwsh"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for unknown shell")
	}
}

func TestRunCompletionHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"completion", "--help"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "Usage: reconc completion") {
		t.Errorf("expected usage banner, got: %s", stdout.String())
	}
}

// --- W7: --auto-claim CI detection ----------------------------------

func TestDetectCIEnvironmentRecognisesCITrue(t *testing.T) {
	t.Setenv("CI", "true")
	if !detectCIEnvironment() {
		t.Error("CI=true should be detected")
	}
	t.Setenv("CI", "1")
	if !detectCIEnvironment() {
		t.Error("CI=1 should be detected")
	}
}

func TestDetectCIEnvironmentRecognisesProviderMarkers(t *testing.T) {
	os.Unsetenv("CI")
	t.Setenv("GITHUB_ACTIONS", "true")
	if !detectCIEnvironment() {
		t.Error("GITHUB_ACTIONS should be detected")
	}
}

func TestDetectCIEnvironmentFalseWhenUnset(t *testing.T) {
	for _, k := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "CIRCLECI", "TRAVIS", "JENKINS_URL", "BUILDKITE", "DRONE", "APPVEYOR", "TEAMCITY_VERSION", "BITBUCKET_BUILD_NUMBER"} {
		os.Unsetenv(k)
	}
	if detectCIEnvironment() {
		t.Error("no CI env set; must return false")
	}
}

func TestRunCheckAutoClaimPopulatesCIGreen(t *testing.T) {
	t.Setenv("CI", "true")
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: require_claim\n    when_paths: ['**']\n    claims: ['ci-green']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	// Without --auto-claim, writing should block (no claim).
	err := Run([]string{"check", repo, "--write", "src/x.go"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Error("expected block without --auto-claim")
	}
	// With --auto-claim in CI env, should pass.
	stdout.Reset()
	if err := Run([]string{"check", repo, "--write", "src/x.go", "--auto-claim"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Errorf("expected pass with --auto-claim in CI, got: %v", err)
	}
}

// --- W5 / W6: diff + watch ------------------------------------------

func TestRunDiffUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"diff"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected usage error for no positionals")
	}
}

func TestRunDiffTwoLocks(t *testing.T) {
	dir := t.TempDir()
	a := `{"rules":[{"id":"r1","kind":"deny_write","mode":"warn"}]}`
	b := `{"rules":[{"id":"r1","kind":"deny_write","mode":"block"},{"id":"r2","kind":"deny_write","mode":"warn"}]}`
	writeCLITestLock(t, filepath.Join(dir, "a.json"), a)
	writeCLITestLock(t, filepath.Join(dir, "b.json"), b)
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"diff", filepath.Join(dir, "a.json"), filepath.Join(dir, "b.json")}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("diff: %v", err)
	}
	for _, want := range []string{"Added (1)", "r2", "Changed (1)", "r1", "mode"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("expected %q in output, got:\n%s", want, stdout.String())
		}
	}
}

func TestRunDiffReportsEnvelopeSourceAndRuleProvenanceChanges(t *testing.T) {
	dir := t.TempDir()
	digest := strings.Repeat("a", 64)
	a := `{"compiler_version":"old","source_digest":"` + strings.Repeat("b", 64) + `","sources":[{"kind":"policy_file","path":"policies/a.yml","content_sha256":"` + digest + `"}],"rules":[{"id":"r1","kind":"deny_write","mode":"warn","source_path":"policies/a.yml"}]}`
	b := `{"compiler_version":"new","source_digest":"` + strings.Repeat("c", 64) + `","sources":[{"kind":"policy_file","path":"policies/moved.yml","content_sha256":"` + digest + `"}],"rules":[{"id":"r1","kind":"deny_write","mode":"warn","source_path":"policies/moved.yml"}]}`
	writeCLITestLock(t, filepath.Join(dir, "a.json"), a)
	writeCLITestLock(t, filepath.Join(dir, "b.json"), b)
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"diff", filepath.Join(dir, "a.json"), filepath.Join(dir, "b.json")}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("diff: %v", err)
	}
	for _, want := range []string{"Envelope changes", "compiler_version", "Source changes", "moved", "Rule provenance changes", "source_path"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("expected %q in output, got:\n%s", want, stdout.String())
		}
	}
}

func TestRunDiffJSON(t *testing.T) {
	dir := t.TempDir()
	a := `{"rules":[]}`
	b := `{"rules":[{"id":"r1","kind":"deny_write","mode":"warn"}]}`
	writeCLITestLock(t, filepath.Join(dir, "a.json"), a)
	writeCLITestLock(t, filepath.Join(dir, "b.json"), b)
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"diff", filepath.Join(dir, "a.json"), filepath.Join(dir, "b.json"), "--json"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("diff --json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("expected JSON, got: %v\n%s", err, stdout.String())
	}
	if _, ok := payload["added"]; !ok {
		t.Error("JSON missing 'added'")
	}
}

func TestRunDiffIdenticalLocks(t *testing.T) {
	dir := t.TempDir()
	body := `{"rules":[{"id":"r1","kind":"deny_write","mode":"warn"}]}`
	for _, f := range []string{"a.json", "b.json"} {
		writeCLITestLock(t, filepath.Join(dir, f), body)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"diff", filepath.Join(dir, "a.json"), filepath.Join(dir, "b.json")}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "No changes") {
		t.Errorf("expected 'No changes', got: %s", stdout.String())
	}
}

func TestRunDiffHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"diff", "--help"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "Usage: reconc diff") {
		t.Errorf("expected usage, got: %s", stdout.String())
	}
}

func TestRunWatchHelpIsRejectedAfterRemoval(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"watch", "--help"}, "0.1.0-test", &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), `unknown subcommand "watch"`) {
		t.Fatalf("removed watch command remained callable: %v", err)
	}
}

func TestRunWatchFlagsAreRejectedAfterRemoval(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"watch", ".", "--interval-ms", "5"}, "0.1.0-test", &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), `unknown subcommand "watch"`) {
		t.Fatalf("removed watch command accepted flags: %v", err)
	}
}

func TestRunWatchRepositoryOperandIsRejectedAfterRemoval(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"watch", t.TempDir()}, "0.1.0-test", &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), `unknown subcommand "watch"`) {
		t.Fatalf("removed watch command accepted a repository operand: %v", err)
	}
}

// --- W20: semantic prose extraction ---------------------------------

func TestRunExtractNoSourceFile(t *testing.T) {
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	err := Run([]string{"extract", repo}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error when no AGENTS.md / CLAUDE.md exists")
	}
}

func TestRunExtractScansAgentsMD(t *testing.T) {
	repo := t.TempDir()
	prose := "# rules\n\nDon't edit generated/**.\nNever commit .env files.\nRun `go test ./...` before committing.\n"
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte(prose), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"extract", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("extract: %v", err)
	}
	for _, want := range []string{"generated/**", "extract-no-secrets", "extract-run-"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("expected %q in output, got:\n%s", want, stdout.String())
		}
	}
}

func TestRunExtractJSON(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("Never commit secrets."), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"extract", repo, "--json"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("extract --json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("expected JSON, got: %v\n%s", err, stdout.String())
	}
	if _, ok := payload["suggestions"]; !ok {
		t.Error("JSON missing 'suggestions' field")
	}
}

func TestRunExtractCustomFile(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "notes.md"), []byte("Don't edit dist/**."), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"extract", repo, "--from", "notes.md"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("extract --from: %v", err)
	}
	if !strings.Contains(stdout.String(), "dist/**") {
		t.Errorf("expected dist/** to be extracted, got: %s", stdout.String())
	}
}

func TestRunExtractRejectsEscapingAndOversizedSources(t *testing.T) {
	repo := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("Never commit secrets."), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	err := Run([]string{"extract", repo, "--from", outside}, "test", &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "repository-relative") {
		t.Fatalf("escaping source error = %v", err)
	}
	oversized := filepath.Join(repo, "large.md")
	file, err := os.Create(oversized)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(maxExtractSourceBytes + 1); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	err = Run([]string{"extract", repo, "--from", "large.md"}, "test", &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "exceeds 8388608 bytes") {
		t.Fatalf("oversized source error = %v", err)
	}
}

func TestRunExtractMutuallyExclusive(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	err := Run([]string{"extract", repo, "--json", "--yaml"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for --json + --yaml")
	}
}

func TestRunExtractHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"extract", "--help"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "Usage: reconc extract") {
		t.Errorf("expected usage, got: %s", stdout.String())
	}
}

// --- W46: post-task-check -------------------------------------------

func TestRunPostTaskCheckPassesOnCleanRepo(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"post-task-check", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("post-task-check should pass for clean repo: %v", err)
	}
	if !strings.Contains(stdout.String(), "All checks passed") {
		t.Errorf("expected pass summary, got:\n%s", stdout.String())
	}
}

// commitGeneratedFile leaves a clean candidate whose last commit changed a
// protected file, which only a range check can see.
func commitGeneratedFile(t *testing.T, repo string) {
	t.Helper()
	commitCLIRepo(t, repo)
	writeCLIFile(t, repo, "gen/x.go", "package gen\n")
	gitCommand(t, repo, "add", "-A")
	gitCommand(t, repo, "commit", "-m", "generated")
}

func TestRunPostTaskCheckFailsOnUnresolvedBlock(t *testing.T) {
	t.Setenv("RECONC_AUDIT", "1")
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")
	commitGeneratedFile(t, repo)
	// Trigger a block so the current candidate has an unresolved receipt.
	var stdout, stderr bytes.Buffer
	_ = Run([]string{"ci", repo, "--base", "HEAD~1"}, "0.1.0-test", &stdout, &stderr)
	stdout.Reset()
	err := Run([]string{"post-task-check", repo}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected post-task-check to fail with unresolved block")
	}
	if code := ExitCode(err); code != 1 {
		t.Errorf("expected exit 1, got %d", code)
	}
}

func TestRunPostTaskCheckRejectsNonPortableLockfileRoot(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	lockfile := filepath.Join(repo, ".reconc", "policy.lock.json")
	rewriteLockfileRoot(t, lockfile, filepath.Join(t.TempDir(), "old-root"))

	var stdout, stderr bytes.Buffer
	err := Run([]string{"post-task-check", repo}, "0.1.0-test", &stdout, &stderr)
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("expected post-task-check to reject non-portable root, got err=%v code=%d", err, ExitCode(err))
	}
	if !strings.Contains(stdout.String(), "portable '.' marker") {
		t.Fatalf("expected portable marker output, got %q", stdout.String())
	}
}

func TestRunPostTaskCheckJSON(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"post-task-check", repo, "--json"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("post-task-check --json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("expected JSON, got: %v\n%s", err, stdout.String())
	}
	if payload["ok"] != true {
		t.Errorf("expected ok=true, got %v", payload)
	}
}

func TestRunPostTaskCheckWindowFlag(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"post-task-check", repo, "--window", "5"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("--window: %v", err)
	}
}

func TestRunPostTaskCheckBadWindow(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"post-task-check", ".", "--window", "notanumber"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for non-int --window")
	}
}

func TestRunPostTaskCheckHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"post-task-check", "--help"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if !strings.Contains(stdout.String(), "Usage: reconc post-task-check") {
		t.Errorf("expected usage, got: %s", stdout.String())
	}
}

func TestRunDonePassesWithTerseOutput(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"done", repo}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("done should pass for clean repo: %v", err)
	}
	if strings.TrimSpace(stdout.String()) != "done" {
		t.Fatalf("expected terse done output, got %q", stdout.String())
	}
}

func TestRunDoneBlocksOnUnresolvedBlock(t *testing.T) {
	t.Setenv("RECONC_AUDIT", "1")
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")
	commitGeneratedFile(t, repo)
	var stdout, stderr bytes.Buffer
	_ = Run([]string{"ci", repo, "--base", "HEAD~1"}, "0.5.0-test", &stdout, &stderr)
	stdout.Reset()
	err := Run([]string{"done", repo}, "0.5.0-test", &stdout, &stderr)
	if err == nil || ExitCode(err) != 2 {
		t.Fatalf("expected done to exit 2 on unresolved block, got err=%v code=%d", err, ExitCode(err))
	}
	if !strings.Contains(stdout.String(), "blocked:") {
		t.Fatalf("expected blocked output, got %q", stdout.String())
	}
}

func TestRunDoneRequiresCurrentCorrectedPassWithoutAudit(t *testing.T) {
	t.Setenv("RECONC_AUDIT", "")
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")
	commitGeneratedFile(t, repo)
	var stdout, stderr bytes.Buffer
	err := Run([]string{"ci", repo, "--base", "HEAD~1"}, "0.5.0-test", &stdout, &stderr)
	if err == nil || ExitCode(err) != 2 {
		t.Fatalf("blocking check did not exit 2: err=%v stdout=%s", err, stdout.String())
	}
	if _, err := os.Stat(filepath.Join(repo, ".reconc", "audit.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("audit must remain disabled, stat err=%v", err)
	}

	stdout.Reset()
	stderr.Reset()
	err = Run([]string{"done", repo, "--window", "1000000"}, "0.5.0-test", &stdout, &stderr)
	if err == nil || ExitCode(err) != 2 {
		t.Fatalf("done manufactured a pass from elapsed-time compatibility input: err=%v stdout=%s", err, stdout.String())
	}
	if !strings.Contains(stdout.String(), "[FAIL] policy/unresolved/r1:") {
		t.Fatalf("done omitted the unresolved current block: %s", stdout.String())
	}
	if count := strings.Count(stdout.String(), "next:"); count != 1 {
		t.Fatalf("done must emit exactly one next action, got %d: %s", count, stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if err := Run([]string{"check", repo}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("corrected explicit check: %v\n%s", err, stdout.String())
	}
	stdout.Reset()
	stderr.Reset()
	if err := Run([]string{"done", repo}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("done rejected corrected current pass: %v\n%s", err, stdout.String())
	}
	if strings.TrimSpace(stdout.String()) != "done" {
		t.Fatalf("unexpected corrected output: %q", stdout.String())
	}
}

func TestRunDoneBlockedJSONHasOneGlobalNextAction(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")
	commitGeneratedFile(t, repo)
	var stdout, stderr bytes.Buffer
	_ = Run([]string{"ci", repo, "--base", "HEAD~1"}, "0.5.0-test", &stdout, &stderr)
	stdout.Reset()
	stderr.Reset()
	err := Run([]string{"done", repo, "--json"}, "0.5.0-test", &stdout, &stderr)
	if err == nil || ExitCode(err) != 2 {
		t.Fatalf("blocked JSON exit: err=%v stdout=%s", err, stdout.String())
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v\n%s", err, stdout.String())
	}
	if payload["decision"] != "block" || strings.TrimSpace(payload["next_action"].(string)) == "" {
		t.Fatalf("missing global block action: %#v", payload)
	}
	checks, ok := payload["checks"].([]interface{})
	if !ok || len(checks) == 0 {
		t.Fatalf("missing checks: %#v", payload)
	}
	for _, raw := range checks {
		check := raw.(map[string]interface{})
		if _, exists := check["next_action"]; exists {
			t.Fatalf("check leaked a second next action: %#v", check)
		}
	}
}

func TestRunDoneBlocksOnNonPortableLockfileRoot(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	lockfile := filepath.Join(repo, ".reconc", "policy.lock.json")
	rewriteLockfileRoot(t, lockfile, filepath.Join(t.TempDir(), "old-root"))

	var stdout, stderr bytes.Buffer
	err := Run([]string{"done", repo}, "0.5.0-test", &stdout, &stderr)
	if err == nil || ExitCode(err) != 2 {
		t.Fatalf("expected done to block on non-portable root, got err=%v code=%d", err, ExitCode(err))
	}
	if !strings.Contains(stdout.String(), "portable '.' marker") {
		t.Fatalf("expected portable marker output, got %q", stdout.String())
	}
}

func rewriteLockfileRoot(t *testing.T, lockfile, root string) {
	t.Helper()
	data, err := os.ReadFile(lockfile)
	if err != nil {
		t.Fatalf("read lockfile: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("parse lockfile: %v", err)
	}
	payload["repo_root"] = root
	updated, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		t.Fatalf("marshal lockfile: %v", err)
	}
	if err := os.WriteFile(lockfile, append(updated, '\n'), 0o644); err != nil {
		t.Fatalf("rewrite lockfile root: %v", err)
	}
}

func TestRunDoneJSON(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"done", repo, "--json"}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("done --json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("expected JSON, got: %v\n%s", err, stdout.String())
	}
	if payload["ok"] != true {
		t.Fatalf("expected ok=true, got %v", payload)
	}
}

func TestRunDoneHelpAndValueValidation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"done", "--help"}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("done --help: %v", err)
	}
	if !strings.Contains(stdout.String(), "Usage: reconc done") {
		t.Fatalf("expected done usage, got %q", stdout.String())
	}

	cases := []struct {
		argv    []string
		wantSub string
	}{
		{argv: []string{"done", "--window"}, wantSub: "--window requires minutes"},
		{argv: []string{"done", "--window", "0"}, wantSub: "--window must be a positive integer"},
		{argv: []string{"done", "--bogus"}, wantSub: "unknown flag"},
	}
	for _, tc := range cases {
		stdout.Reset()
		stderr.Reset()
		err := Run(tc.argv, "0.5.0-test", &stdout, &stderr)
		if err == nil {
			t.Fatalf("expected error for %v", tc.argv)
		}
		if !strings.Contains(err.Error(), tc.wantSub) {
			t.Fatalf("error %q does not contain %q", err.Error(), tc.wantSub)
		}
	}
}

// --- W51: `reconc start` canonical onboarding doc -------------------

func TestRunStartStdout(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"start", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("start: %v", err)
	}
	out := stdout.String()
	if strings.TrimSpace(out) == "" || !strings.Contains(out, repo) {
		t.Errorf("start output did not render repository data: %q", out)
	}
}

func TestRunStartJSON(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"start", repo, "--json"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("start --json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("expected JSON, got: %v\n%s", err, stdout.String())
	}
	if _, ok := payload["lockfile_status"]; !ok {
		t.Error("JSON payload missing lockfile_status")
	}
}

func TestRunStartRejectsRemovedWriteModeWithoutMutation(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	var stdout, stderr bytes.Buffer
	err := Run([]string{"start", repo, "--write", "start.md"}, "0.1.0-test", &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Fatalf("removed write mode must be rejected, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(repo, "start.md")); !os.IsNotExist(statErr) {
		t.Fatalf("read-only start created a file: %v", statErr)
	}
}

func TestRunStartRejectsRemovedForceAndPreservesExistingFile(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	if err := os.WriteFile(filepath.Join(repo, "start.md"), []byte("existing"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	err := Run([]string{"start", repo, "--force"}, "0.1.0-test", &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Fatalf("removed --force must be rejected, got %v", err)
	}
	body, readErr := os.ReadFile(filepath.Join(repo, "start.md"))
	if readErr != nil || string(body) != "existing" {
		t.Fatalf("existing file changed: %q err=%v", body, readErr)
	}
}

func TestRunStartRejectsExtraRepositoryOperand(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	var stdout, stderr bytes.Buffer
	err := Run([]string{"start", repo, repo}, "0.1.0-test", &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "at most one repo") {
		t.Fatalf("extra repository operand must be rejected: %v", err)
	}
}

func TestRunStartRejectsConflictingOutputModes(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	var stdout, stderr bytes.Buffer
	err := Run([]string{"start", repo, "--json", "--minimal"}, "0.1.0-test", &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("conflicting output modes must be rejected: %v", err)
	}
}

func TestRunStartHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"start", "--help"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stdout.String(), "reconc start") {
		t.Errorf("expected usage banner, got: %s", stdout.String())
	}
}

// --- W43: context size guard -----------------------------------------

func TestRunContextMissingSubcommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"context"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for missing subcommand")
	}
}

func TestRunContextSizeUnderBudget(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("small"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"context", "size", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("context size should pass for small repo: %v", err)
	}
	if !strings.Contains(stdout.String(), "[OK]") {
		t.Errorf("expected OK status, got:\n%s", stdout.String())
	}
}

func TestRunContextSizeOverBudgetExits1(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), bytes.Repeat([]byte("x"), 4000), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	err := Run([]string{"context", "size", repo, "--limit", "100"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected CLIError for over-budget")
	}
	if code := ExitCode(err); code != 1 {
		t.Errorf("expected exit 1, got %d", code)
	}
	if !strings.Contains(stdout.String(), "OVER BUDGET") {
		t.Errorf("expected OVER BUDGET banner, got:\n%s", stdout.String())
	}
}

func TestRunContextSizeJSON(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"context", "size", repo, "--json"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("context size --json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("expected valid JSON, got: %v\n%s", err, stdout.String())
	}
	if payload["over_budget"] != false {
		t.Errorf("expected over_budget=false, got %v", payload["over_budget"])
	}
}

func TestRunContextSizeCustomFiles(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "my.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"context", "size", repo, "--files", "my.md"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("context size --files: %v", err)
	}
	if !strings.Contains(stdout.String(), "my.md") {
		t.Errorf("expected my.md in output, got:\n%s", stdout.String())
	}
	// Default files should NOT appear when --files overrides.
	if strings.Contains(stdout.String(), "docs/changelog.md") {
		t.Errorf("default files should not appear when --files is given")
	}
}

func TestRunContextSizeUnknownFlag(t *testing.T) {
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	err := Run([]string{"context", "size", repo, "--nope"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for unknown flag")
	}
}

func TestRunContextSizeBadLimit(t *testing.T) {
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	err := Run([]string{"context", "size", repo, "--limit", "notanumber"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for non-integer --limit")
	}
}

func TestRunContextHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"context", "--help"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stdout.String(), "reconc context size") {
		t.Errorf("expected usage banner, got: %s", stdout.String())
	}
}

// --- W44: session-briefing -------------------------------------------

func TestRunSessionBriefingNonExistentDir(t *testing.T) {
	var stdout, stderr bytes.Buffer
	// session-briefing is always informational, never errors out.
	if err := Run([]string{"session-briefing", "/definitely/not/a/real/path"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("session-briefing should not fail on missing path: %v", err)
	}
	if !strings.Contains(stdout.String(), "discovery error") {
		t.Errorf("expected discovery-error message for missing path, got:\n%s", stdout.String())
	}
}

func TestRunSessionBriefingUninitializedRepo(t *testing.T) {
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"session-briefing", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("session-briefing: %v", err)
	}
	out := stdout.String()
	if !strings.Contains(out, "no reconc config") {
		t.Errorf("expected 'no reconc config' message, got:\n%s", out)
	}
	if !strings.Contains(out, "reconc init") {
		t.Errorf("expected next-step hint to mention init, got:\n%s", out)
	}
}

func TestRunSessionBriefingDiscoveredRepo(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"session-briefing", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("session-briefing: %v", err)
	}
	out := stdout.String()
	for _, want := range []string{"Policy delta:", "fresh"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in briefing, got:\n%s", want, out)
		}
	}
}

func TestRunTUIDiscoveredRepo(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"tui", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("tui: %v", err)
	}
	out := stdout.String()
	for _, want := range []string{"reconc tui:", "lockfile:   fresh", "Sources:", "Rules:", "r1"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in tui output, got:\n%s", want, out)
		}
	}
}

func TestRunTUIJSONOutput(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"tui", repo, "--json"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("tui --json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("expected JSON, got: %v\n%s", err, stdout.String())
	}
	if payload["lockfile_status"] != "fresh" {
		t.Errorf("expected lockfile_status=fresh, got %v", payload["lockfile_status"])
	}
	if rc, ok := payload["rule_count"].(float64); !ok || rc != 1 {
		t.Errorf("expected rule_count=1, got %v", payload["rule_count"])
	}
}

func TestRunSessionBriefingJSONOutput(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"session-briefing", repo, "--json"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("session-briefing --json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("expected JSON, got: %v\n%s", err, stdout.String())
	}
	if payload["policy_delta"] != "fresh" {
		t.Errorf("expected policy_delta=fresh, got %v", payload["policy_delta"])
	}
}

func TestRunSessionBriefingFindsTaskWithoutPolicyConfig(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "docs/tasks"), 0o755); err != nil {
		t.Fatal(err)
	}
	overview := "# TASK Control Plane\n\n## Active\n\n- [~] 001 Standalone -> tasks/001-standalone.md\n\n## Queue\n\n## Blocked\n\n## Done\n"
	detail := "# TASK 001: Standalone\n\n## Why\n\nReason.\n\n## Acceptance\n\n- Result.\n\n## Sub-Tasks\n\n- [~] Work\n\n## Notes\n\nNone.\n\n## Deviations\n\nNone.\n"
	if err := os.WriteFile(filepath.Join(repo, "docs/tasks.md"), []byte(overview), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "docs/tasks/001-standalone.md"), []byte(detail), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"session-briefing", repo, "--json"}, "test", &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), `"id": "001"`) || !strings.Contains(stdout.String(), `"current_sub_task": "Work"`) {
		t.Fatalf("standalone TASK missing from briefing: %s", stdout.String())
	}
}

func TestRunSessionBriefingSkipsAggregateAuditHistory(t *testing.T) {
	t.Setenv("RECONC_AUDIT", "1")
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")
	// Trigger a few audit entries.
	var stdout, stderr bytes.Buffer
	for i := 0; i < 3; i++ {
		stdout.Reset()
		_ = Run([]string{"check", repo, "--write", "gen/x.go"}, "0.1.0-test", &stdout, &stderr)
	}
	stdout.Reset()
	if err := Run([]string{"session-briefing", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("session-briefing: %v", err)
	}
	out := stdout.String()
	if strings.Contains(out, "3 entries") || strings.Contains(out, "Top rule:") {
		t.Errorf("session hot path must omit aggregate audit history, got:\n%s", out)
	}
	if !strings.Contains(out, "Policy delta:  fresh") {
		t.Errorf("expected compact current policy state, got:\n%s", out)
	}
}

func TestRunSessionBriefingBoundsCurrentPolicyFeedback(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: m\n")
	state, err := startTestSession(repo, "briefing-bounds")
	if err != nil {
		t.Fatal(err)
	}
	report := runtime.NewEmptyReport(repo, filepath.Join(repo, ".reconc/policy.lock.json"), policy.ModeWarn, runtime.ExecutionInputs{})
	report.Violations = []runtime.Violation{{
		RuleID: "very-long-gate", Mode: policy.ModeBlock,
		RecommendedAction: strings.Repeat("run exact evidence command ", 100),
	}}
	report.Finalize()
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(state.ReportPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state.ReportPath, body, 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"session-briefing", repo, "--json"}, "test", &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if stdout.Len() > 1800 {
		t.Fatalf("briefing exceeded bounded output: %d bytes\n%s", stdout.Len(), stdout.String())
	}
	for _, want := range []string{"very-long-gate", "report_path", "historical_policy_blockers", "policy_report_status", "run exact evidence command"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("briefing missing %q: %s", want, stdout.String())
		}
	}
	if strings.Contains(stdout.String(), `"policy_blockers"`) {
		t.Fatalf("unbound saved report must not override current remediation: %s", stdout.String())
	}
}

func TestRunSessionBriefingPreservesExactPolicyRuleID(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t, "rules: []\n")
	state, err := startTestSession(repo, "briefing-exact-rule-id")
	if err != nil {
		t.Fatal(err)
	}
	ruleID := "gate  " + strings.Repeat("rule/", 80)
	report := runtime.NewEmptyReport(repo, filepath.Join(repo, ".reconc/policy.lock.json"), policy.ModeBlock, runtime.Empty())
	report.Violations = []runtime.Violation{{
		RuleID: ruleID, Mode: policy.ModeBlock, Message: "blocked",
	}}
	report.Finalize()
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(state.ReportPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state.ReportPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"session-briefing", repo, "--json"}, "test", &stdout, &stderr); err != nil {
		t.Fatalf("session-briefing: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	blockers, ok := payload["historical_policy_blockers"].([]any)
	if !ok || len(blockers) != 1 {
		t.Fatalf("historical blockers = %#v", payload["historical_policy_blockers"])
	}
	blocker, ok := blockers[0].(map[string]any)
	if !ok || blocker["id"] != ruleID {
		t.Fatalf("rule ID was not preserved exactly: %#v", blockers[0])
	}
	displayID, _ := blocker["display_id"].(string)
	if displayID == ruleID || len([]rune(displayID)) > 240 {
		t.Fatalf("rule ID display = %q, want bounded display distinct from exact ID", displayID)
	}
}

func TestRunSessionBriefingReportsOversizedSavedPolicyReport(t *testing.T) {
	// A long report path must not truncate the reason out of the bounded text.
	t.Setenv("RECONC_HOME", filepath.Join(t.TempDir(), strings.Repeat("long-temporary-directory/", 12)))
	repo := makeAssertRepo(t, "rules: []\n")
	state, err := startTestSession(repo, "briefing-oversize")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(state.ReportPath), 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(state.ReportPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(maxBriefingReportBytes + 1); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"session-briefing", repo, "--json"}, "test", &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	var briefing struct {
		Status     string `json:"policy_report_status"`
		Error      string `json:"policy_report_error"`
		ReportPath string `json:"report_path"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &briefing); err != nil {
		t.Fatalf("decode briefing: %v\n%s", err, stdout.String())
	}
	if briefing.Status != string(agentsession.SessionReportUnavailable) || briefing.Error != fmt.Sprintf("saved report exceeds %d bytes", maxBriefingReportBytes) || briefing.ReportPath != state.ReportPath {
		t.Fatalf("oversized report diagnostic = %+v", briefing)
	}
}

func TestRunSessionBriefingReportsWrongRootSavedPolicyReport(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t, "rules: []\n")
	state, err := startTestSession(repo, "briefing-wrong-root")
	if err != nil {
		t.Fatal(err)
	}
	foreign := t.TempDir()
	report := runtime.NewEmptyReport(foreign, filepath.Join(foreign, ".reconc", "policy.lock.json"), policy.ModeBlock, runtime.Empty())
	report.Violations = []runtime.Violation{{RuleID: "foreign-gate", Mode: policy.ModeBlock, Message: "foreign"}}
	report.Finalize()
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(state.ReportPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state.ReportPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"session-briefing", repo, "--json"}, "test", &stdout, &stderr); err != nil {
		t.Fatalf("session-briefing: %v", err)
	}
	if !strings.Contains(stdout.String(), `"policy_report_status": "unavailable"`) || !strings.Contains(stdout.String(), "different repository") {
		t.Fatalf("wrong-root report diagnostic = %s", stdout.String())
	}
	if strings.Contains(stdout.String(), `"policy_blockers"`) {
		t.Fatalf("wrong-root report must not become current blockers: %s", stdout.String())
	}
}

func TestRunSessionBriefingKeepsReportHistoricalWhenLockfileIsStale(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t, "rules:\n  - id: current-rule\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: current\n")
	state, err := startTestSession(repo, "briefing-stale-lock")
	if err != nil {
		t.Fatal(err)
	}
	report := runtime.NewEmptyReport(repo, filepath.Join(repo, ".reconc", "policy.lock.json"), policy.ModeBlock, runtime.Empty())
	report.Violations = []runtime.Violation{{RuleID: "old-rule", Mode: policy.ModeBlock, Message: "old"}}
	report.Finalize()
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(state.ReportPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state.ReportPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	policyPath := filepath.Join(repo, "policies", "rules.yml")
	policyBody, err := os.ReadFile(policyPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(policyPath, append(policyBody, []byte("\n# changed after report\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"session-briefing", repo, "--json"}, "test", &stdout, &stderr); err != nil {
		t.Fatalf("session-briefing: %v", err)
	}
	if !strings.Contains(stdout.String(), `"policy_report_status": "historical"`) || !strings.Contains(stdout.String(), "old-rule") {
		t.Fatalf("stale lockfile report was not retained historically: %s", stdout.String())
	}
	if strings.Contains(stdout.String(), `"policy_blockers"`) {
		t.Fatalf("stale lockfile report must not become current blockers: %s", stdout.String())
	}
}

func TestRunSessionBriefingHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"session-briefing", "--help"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stdout.String(), "Usage: reconc session-briefing") {
		t.Errorf("expected usage banner, got: %s", stdout.String())
	}
}

// --- W18: rule templates --------------------------------------------

func TestRunTemplateMissingSubcommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"template"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for missing subcommand")
	}
}

func TestRunTemplateList(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"template", "list"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("template list: %v", err)
	}
	out := stdout.String()
	for _, want := range []string{"tests-follow-source", "no-generated-writes", "public-api-compatibility", "schema-migration-safety", "generated-artifact-consistency", "performance-budget", "builtin"} {
		if !strings.Contains(out, want) {
			t.Errorf("template list missing %q; got:\n%s", want, out)
		}
	}
}

func TestRunTemplateListJSON(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"template", "list", "--json"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("template list --json: %v", err)
	}
	var list []map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &list); err != nil {
		t.Fatalf("expected JSON array, got: %v\n%s", err, stdout.String())
	}
	if len(list) < 4 {
		t.Errorf("expected at least 4 templates, got %d", len(list))
	}
	for _, item := range list {
		if item["name"] == "performance-budget" {
			if _, ok := item["recipe"].(map[string]interface{}); !ok {
				t.Fatalf("performance-budget JSON omitted recipe metadata: %#v", item)
			}
		}
	}
}

func TestRunTemplateShow(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"template", "show", "tests-follow-source"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("template show: %v", err)
	}
	out := stdout.String()
	for _, want := range []string{"tests-follow-source", "couple_change", "builtin"} {
		if !strings.Contains(out, want) {
			t.Errorf("template show missing %q; got:\n%s", want, out)
		}
	}
}

func TestRunTemplateShowEvidenceRecipeMetadata(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"template", "show", "performance-budget"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("template show: %v", err)
	}
	for _, want := range []string{"Recipe:", "contract: performance-budget", "command_identity:", "evidence_identity:", "required_rule_fields:", "examples:"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("template show missing %q; got:\n%s", want, stdout.String())
		}
	}
}

func TestRunTemplateShowUnknown(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"template", "show", "bogus-name"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for unknown template")
	}
}

func TestRunTemplateShowMissingName(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"template", "show"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for missing template name")
	}
}

func TestRunTemplateHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"template", "--help"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stdout.String(), "reconc template") {
		t.Errorf("expected usage banner, got: %s", stdout.String())
	}
}

// --- W29: audit log -------------------------------------------------

func TestRunAuditMissingSubcommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"audit"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for missing subcommand")
	}
}

func TestRunAuditUnknownSubcommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"audit", "noop"}, "0.1.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for unknown subcommand")
	}
}

func TestRunAuditTailEmpty(t *testing.T) {
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"audit", "tail", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("audit tail: %v", err)
	}
	if !strings.Contains(stdout.String(), "No audit entries") {
		t.Errorf("expected empty-state, got: %s", stdout.String())
	}
}

func TestRunAuditTailReadsLog(t *testing.T) {
	repo := t.TempDir()
	appendCLIAuditRecords(t, repo, cliAuditRecord{
		timestamp: "2026-04-14T00:00:00Z", event: "check", decision: "pass", ok: true,
	})
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"audit", "tail", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("audit tail: %v", err)
	}
	if !strings.Contains(stdout.String(), "check") || !strings.Contains(stdout.String(), "pass") {
		t.Errorf("expected tail output to contain entry, got: %s", stdout.String())
	}
}

func TestRunAuditTailJSON(t *testing.T) {
	repo := t.TempDir()
	appendCLIAuditRecords(t, repo, cliAuditRecord{
		timestamp: "2026-04-14T00:00:00Z", event: "check", decision: "block",
		violationCount: 1, blockingCount: 1, ruleIDs: []string{"r1"},
	})
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"audit", "tail", repo, "--json"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("audit tail --json: %v", err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &entries); err != nil {
		t.Fatalf("expected valid JSON array, got: %v\n%s", err, stdout.String())
	}
	if len(entries) != 1 {
		t.Errorf("expected 1 entry, got %d", len(entries))
	}
}

func TestRunAuditStatsEmpty(t *testing.T) {
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"audit", "stats", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("audit stats: %v", err)
	}
	if !strings.Contains(stdout.String(), "No audit entries") {
		t.Errorf("expected empty-state, got: %s", stdout.String())
	}
}

func TestRunAuditStatsJSON(t *testing.T) {
	repo := t.TempDir()
	appendCLIAuditRecords(t, repo, cliAuditRecord{
		timestamp: "2026-04-14T00:00:00Z", event: "check", decision: "block",
		blockingCount: 1, ruleIDs: []string{"r1"},
	})
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"audit", "stats", repo, "--json"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("audit stats --json: %v", err)
	}
	var payload2 map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload2); err != nil {
		t.Fatalf("expected JSON, got: %v\n%s", err, stdout.String())
	}
	if payload2["total_entries"].(float64) != 1 {
		t.Errorf("expected total_entries=1, got: %v", payload2["total_entries"])
	}
}

func TestRunAuditExport(t *testing.T) {
	repo := t.TempDir()
	appendCLIAuditRecords(t, repo, cliAuditRecord{
		timestamp: "2026-04-14T00:00:00Z", event: "check", decision: "pass", ok: true,
	})
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"audit", "export", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("audit export: %v", err)
	}
	var exported map[string]interface{}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &exported); err != nil {
		t.Fatalf("audit export is not JSONL: %v\n%s", err, stdout.String())
	}
	if exported["event"] != "check" || exported["decision"] != "pass" ||
		exported["chain_version"] == "" || exported["digest"] == "" {
		t.Errorf("export omitted chained audit evidence: %#v", exported)
	}
}

func TestRunAuditHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"audit", "--help"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stdout.String(), "reconc audit") {
		t.Errorf("expected help output, got: %s", stdout.String())
	}
}

func TestAuditIntegrationWithCheckEnablesLogging(t *testing.T) {
	// End-to-end: RECONC_AUDIT=1 + `reconc check` should produce a log line.
	t.Setenv("RECONC_AUDIT", "1")
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# t\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "policies"), 0o755); err != nil {
		t.Fatal(err)
	}
	rules := "rules:\n  - id: r1\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: no\n"
	if err := os.WriteFile(filepath.Join(repo, "policies", "rules.yml"), []byte(rules), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	_ = Run([]string{"compile", repo}, "0.1.0-test", &stdout, &stderr)
	stdout.Reset()
	_ = Run([]string{"check", repo, "--write", "gen/x.go"}, "0.1.0-test", &stdout, &stderr)

	// Log file should now exist and contain exactly one entry.
	data, err := os.ReadFile(filepath.Join(repo, ".reconc", "audit.jsonl"))
	if err != nil {
		t.Fatalf("expected audit log created, got: %v", err)
	}
	if !strings.Contains(string(data), `"event":"check"`) {
		t.Errorf("expected 'check' event in log, got:\n%s", string(data))
	}
	if !strings.Contains(string(data), `"decision":"block"`) {
		t.Errorf("expected block decision in log, got:\n%s", string(data))
	}
}

func TestAuditDisabledByDefault(t *testing.T) {
	// Ensure audit stays off when RECONC_AUDIT is unset.
	t.Setenv("RECONC_AUDIT", "")
	os.Unsetenv("RECONC_AUDIT")
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# t\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "policies"), 0o755); err != nil {
		t.Fatal(err)
	}
	rules := "rules:\n  - id: r1\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: no\n"
	if err := os.WriteFile(filepath.Join(repo, "policies", "rules.yml"), []byte(rules), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	_ = Run([]string{"compile", repo}, "0.1.0-test", &stdout, &stderr)
	stdout.Reset()
	_ = Run([]string{"check", repo, "--write", "gen/x.go"}, "0.1.0-test", &stdout, &stderr)

	if _, err := os.Stat(filepath.Join(repo, ".reconc", "audit.jsonl")); err == nil {
		t.Error("audit log should not be created when RECONC_AUDIT is unset")
	}
}

func TestRunCompileStrictConflictsPassesWhenClean(t *testing.T) {
	// Fresh repo with no conflicts.
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# t\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "policies"), 0o755); err != nil {
		t.Fatal(err)
	}
	rules := "rules:\n  - id: r1\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: no\n"
	if err := os.WriteFile(filepath.Join(repo, "policies", "rules.yml"), []byte(rules), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"compile", repo, "--strict-conflicts"}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Errorf("clean ruleset under --strict-conflicts should succeed; got %v", err)
	}
}

// --- help-text coverage sweep ---------------------------------------

func TestEverySubcommandHasHelpOutput(t *testing.T) {
	// For every entry in canonical command metadata, invoking
	// `<cmd> --help` must succeed (exit 0) and produce some non-empty
	// output. Catches help-text drift (commands that gain a dispatch
	// case but forget the -h branch).
	for _, s := range commandmeta.All() {
		t.Run(s.Name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			// Command groups render their own top-level help, so this remains
			// independent of each group's leaf names.
			argv := []string{s.Name, "--help"}
			switch s.Name {
			case "hook", "preset", "template", "audit", "context", "completion":
				// Multi-subcommand; top-level --help suffices.
			}
			if err := Run(argv, "0.5.0-test", &stdout, &stderr); err != nil {
				// Some dispatch surfaces return 1 on "--help needs
				// more args". Acceptable as long as help text is
				// emitted somewhere.
				if stdout.Len() == 0 && stderr.Len() == 0 {
					t.Errorf("%s --help produced no output AND errored: %v", s.Name, err)
				}
			}
			combined := stdout.String() + stderr.String()
			if !strings.Contains(combined, s.Name) {
				// Help output should at minimum mention the command name.
				// Loose-but-catches-missing-help assertion.
				t.Errorf("%s --help output does not mention the command name, got:\n%s", s.Name, combined)
			}
		})
	}
}

// --- coverage for low-coverage CLI commands -------------------------

func TestRunHookGenerateGitPreCommit(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"hook", "generate", "git-pre-commit"}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("hook generate: %v", err)
	}
	if !strings.Contains(stdout.String(), "reconc ci") {
		t.Errorf("expected generated pre-commit to run reconc ci, got:\n%s", stdout.String())
	}
}

func TestRunHookGenerateClaudeCode(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"hook", "generate", "claude-code", "--json"}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("hook generate claude-code: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("expected JSON: %v", err)
	}
}

func TestRunHookGenerateUnknownKindErrors(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"hook", "generate", "bogus"}, "0.5.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for unknown kind")
	}
}

func TestRunHookInstallGitPreCommit(t *testing.T) {
	repo := t.TempDir()
	initGitRepo(t, repo)
	gitDir := filepath.Join(repo, ".git")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"hook", "install", "git-pre-commit", repo}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("hook install: %v", err)
	}
	hookPath := filepath.Join(gitDir, "hooks", "pre-commit")
	if _, err := os.Stat(hookPath); err != nil {
		t.Errorf("pre-commit hook not installed: %v", err)
	}
}

func TestRunPresetList(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"preset", "list"}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("preset list: %v", err)
	}
	for _, want := range []string{"agent", "default", "docs-sync", "release", "strict"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("preset list missing %q", want)
		}
	}
}

func TestRunPresetShowBuiltin(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"preset", "show", "default"}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("preset show: %v", err)
	}
	if !strings.Contains(stdout.String(), "default") {
		t.Errorf("preset show output missing preset name, got: %s", stdout.String())
	}
}

func TestRunPresetShowUnknown(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	var stdout, stderr bytes.Buffer
	err := Run([]string{"preset", "show", "definitely-not-a-preset"}, "0.5.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for unknown preset")
	}
}

func TestRunPresetListJSON(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"preset", "list", "--json"}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("preset list --json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("expected JSON: %v", err)
	}
	presets, _ := payload["presets"].([]any)
	if len(presets) < 3 {
		t.Errorf("expected at least 3 bundled presets, got %d", len(presets))
	}
}

func TestGitIsCleanOnNonGitRepo(t *testing.T) {
	repo := t.TempDir()
	clean, _ := gitIsClean(repo)
	if !clean {
		t.Error("non-git repo must be treated as clean (no-op)")
	}
}

func TestRunInitFull(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	initGitRepo(t, repo)
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"init", repo}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("init: %v", err)
	}
	// Check .reconc.yml + lockfile + pre-commit hook all created.
	for _, path := range []string{
		".reconc.yml",
		"AGENTS.md",
		".reconc/policy.lock.json",
		".git/hooks/pre-commit",
	} {
		if _, err := os.Stat(filepath.Join(repo, path)); err != nil {
			t.Errorf("init: %s not created: %v", path, err)
		}
	}
}

func TestRunInitJSON(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"init", repo, "--json"}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("init --json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("expected JSON, got: %v\n%s", err, stdout.String())
	}
	if payload["repo_root"] == "" {
		t.Errorf("init JSON missing repo_root")
	}
}

func TestRunInitRefuseExistingWithoutForce(t *testing.T) {
	repo := t.TempDir()
	// Pre-seed .reconc.yml so init's overwrite-guard fires.
	if err := os.WriteFile(filepath.Join(repo, ".reconc.yml"), []byte("existing"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECONC_HOME", t.TempDir())
	var stdout, stderr bytes.Buffer
	err := Run([]string{"init", repo}, "0.5.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error when .reconc.yml exists without --force")
	}
}

func TestRunInitRejectsForceWithoutOverwritingExisting(t *testing.T) {
	repo := t.TempDir()
	original := []byte("existing")
	if err := os.WriteFile(filepath.Join(repo, ".reconc.yml"), original, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECONC_HOME", t.TempDir())
	var stdout, stderr bytes.Buffer
	err := Run([]string{"init", repo, "--force"}, "0.5.0-test", &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "--force is unsupported") {
		t.Fatalf("init --force error = %v", err)
	}
	body, readErr := os.ReadFile(filepath.Join(repo, ".reconc.yml"))
	if readErr != nil || !bytes.Equal(body, original) {
		t.Fatalf("rejected init changed policy: body=%q err=%v", body, readErr)
	}
}

func TestRunStatusOnFreshRepo(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"status", repo}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("status: %v", err)
	}
	// Should print something non-empty describing the pristine state.
	if stdout.Len() == 0 {
		t.Error("status produced no output")
	}
}

func TestReadOnlyCommandsNeverCreateLockfile(t *testing.T) {
	commands := map[string]func(string) []string{
		"assert":          func(repo string) []string { return []string{"assert", "missing-rule", repo} },
		"can":             func(repo string) []string { return []string{"can", "write", "x.go", repo} },
		"check":           func(repo string) []string { return []string{"check", repo} },
		"ci":              func(repo string) []string { return []string{"ci", repo, "--staged"} },
		"doctor":          func(repo string) []string { return []string{"doctor", repo, "--deep"} },
		"done":            func(repo string) []string { return []string{"done", repo, "--json"} },
		"post-task-check": func(repo string) []string { return []string{"post-task-check", repo, "--json"} },
		"session-briefing": func(repo string) []string {
			return []string{"session-briefing", repo, "--json"}
		},
		"start":  func(repo string) []string { return []string{"start", repo, "--json"} },
		"status": func(repo string) []string { return []string{"status", repo, "--json"} },
		"tui":    func(repo string) []string { return []string{"tui", repo, "--json"} },
		"verify": func(repo string) []string { return []string{"verify", repo, "--json"} },
		"why":    func(repo string) []string { return []string{"why", "missing-rule", repo} },
	}
	for name, argv := range commands {
		t.Run(name, func(t *testing.T) {
			t.Setenv("RECONC_HOME", t.TempDir())
			t.Setenv("RECONC_AUDIT", "0")
			repo := t.TempDir()
			if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# project\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if name == "ci" {
				initGitRepo(t, repo)
			}
			var stdout, stderr bytes.Buffer
			_ = Run(argv(repo), "0.1.0-test", &stdout, &stderr)
			lockPath := filepath.Join(repo, ".reconc", "policy.lock.json")
			if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
				t.Fatalf("%s wrote a lockfile: %v", name, err)
			}
		})
	}
}

func TestRunStatusIsReadOnlyWhenLockfileMissing(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".reconc.yml"), []byte("rules: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"status", repo}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("status: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".reconc", "policy.lock.json")); !os.IsNotExist(err) {
		t.Fatalf("status must not create a lockfile; stat err=%v", err)
	}
	if !strings.Contains(stdout.String(), "reconc refresh .") {
		t.Fatalf("expected explicit refresh guidance in status output, got %q", stdout.String())
	}
}

func TestRunStatusRejectsSchemaDriftWithoutWriting(t *testing.T) {
	repo := makeCheckRepo(t,
		"rules:\n  - id: r\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	lockPath := filepath.Join(repo, ".reconc", "policy.lock.json")
	data, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	drifted := []byte(strings.Replace(string(data), compiler.DefaultLockfileSchema, "https://invalid.example/policy-lock/v1", 1))
	if err := os.WriteFile(lockPath, drifted, 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if err := Run([]string{"status", repo}, "0.1.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(stdout.String(), "[ISSUE]") || !strings.Contains(stdout.String(), "reconc refresh .") {
		t.Fatalf("status accepted schema drift: %s", stdout.String())
	}
	after, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, drifted) {
		t.Fatal("status modified the schema-drifted lockfile")
	}
}

func TestRunDoctorDeepIsReadOnlyWhenLockfileMissing(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".reconc.yml"), []byte("rules: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	err := Run([]string{"doctor", repo, "--deep"}, "0.5.0-test", &stdout, &stderr)
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("doctor --deep should report a missing lockfile as failure: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".reconc", "policy.lock.json")); !os.IsNotExist(err) {
		t.Fatalf("doctor --deep must not create lockfile; stat err=%v", err)
	}
	if !strings.Contains(stdout.String(), "reconc refresh .") {
		t.Fatalf("expected explicit refresh guidance in doctor output, got %q", stdout.String())
	}
}

func TestRunSessionBriefingIsReadOnlyWhenLockfileMissing(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".reconc.yml"), []byte("rules: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"session-briefing", repo}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("session-briefing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".reconc", "policy.lock.json")); !os.IsNotExist(err) {
		t.Fatalf("session-briefing must not create a lockfile; stat err=%v", err)
	}
	if !strings.Contains(stdout.String(), "reconc refresh "+repo) {
		t.Fatalf("expected explicit refresh guidance in session-briefing output, got %q", stdout.String())
	}
}

func TestRunCIStagedFailsOnNonGit(t *testing.T) {
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	err := Run([]string{"ci", repo, "--staged"}, "0.5.0-test", &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for ci --staged on non-git repo")
	}
}

func TestRunCIStagedInheritsReadButRejectsUnboundCommandEvidence(t *testing.T) {
	repo := makeCheckRepo(t,
		"rules:\n  - id: tests-must-pass\n    kind: require_command_success\n    when_paths: ['src/**']\n    commands: ['cd tools/reconc && go test ./...']\n    mode: block\n    message: tests must pass\n  - id: architecture-read\n    kind: require_read\n    paths: ['src/**']\n    before_paths: ['docs/architecture.md']\n    mode: block\n    message: architecture read required\n")
	initGitRepo(t, repo)
	if err := os.MkdirAll(filepath.Join(repo, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "src", "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "docs", "architecture.md"), []byte("# Architecture\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "add", ".")
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add failed: %v\n%s", err, string(out))
	}

	if result := agentsession.RunSessionStart(repo, []byte(`{"session_id":"s1"}`)); result.ExitCode != 0 {
		t.Fatalf("session start failed: %s", result.Stderr)
	}
	readPayload := `{"session_id":"s1","tool_name":"Read","tool_input":{"file_path":"docs/architecture.md"}}`
	if result := recordTestToolUse(repo, []byte(readPayload)); result.ExitCode != 0 || result.Stderr != "" {
		t.Fatalf("read post tool failed: exit=%d stderr=%s", result.ExitCode, result.Stderr)
	}
	writePayload := `{"session_id":"s1","tool_name":"Write","tool_input":{"file_path":"src/main.go"}}`
	if result := recordTestToolUse(repo, []byte(writePayload)); result.ExitCode != 0 || result.Stderr != "" {
		t.Fatalf("write post tool failed: exit=%d stderr=%s", result.ExitCode, result.Stderr)
	}
	payload := `{"session_id":"s1","tool_name":"Bash","tool_input":{"command":"cd tools/reconc && go test ./..."},"tool_response":{"exit_code":0}}`
	if result := recordTestToolUse(repo, []byte(payload)); result.ExitCode != 0 || result.Stderr != "" {
		t.Fatalf("post tool failed: exit=%d stderr=%s", result.ExitCode, result.Stderr)
	}

	var stdout, stderr bytes.Buffer
	err := Run([]string{"ci", repo, "--staged"}, "0.5.0-test", &stdout, &stderr)
	if ExitCode(err) != 2 || !strings.Contains(stdout.String(), "tests-must-pass") {
		t.Fatalf("ci accepted unbound active-session command evidence: err=%v\nstdout=%s\nstderr=%s", err, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String(), "architecture-read") {
		t.Fatalf("ci did not inherit active-session read evidence:\n%s", stdout.String())
	}
}

func TestRunFixAndExplainAcceptEmptyInputs(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['gen/**']\n    mode: block\n    message: no gen\n")

	var stdout, stderr bytes.Buffer
	if err := Run([]string{"fix", repo}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Errorf("fix with no violations should not error: %v", err)
	}
	stdout.Reset()
	if err := Run([]string{"explain", repo}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Errorf("explain with no violations should not error: %v", err)
	}
}

// --- --output PATH coverage -----------------------------------------

func TestRunInitWritesOutputFile(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	stdout, _ := runCommandWithOutputFile(t, "0.5.0-test", []string{"init", repo, "--json"})
	if !strings.Contains(stdout, `"repo_root"`) {
		t.Errorf("expected init JSON in stdout, got: %s", stdout)
	}
}

func TestRunCompileWritesOutputFile(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# project\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout, _ := runCommandWithOutputFile(t, "0.5.0-test", []string{"compile", repo, "--json"})
	if !strings.Contains(stdout, `"compiler_version"`) {
		t.Errorf("expected compile JSON in stdout, got: %s", stdout)
	}
}

func TestRunDoctorWritesOutputFile(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# agents\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout, _ := runCommandWithOutputFile(t, "0.5.0-test", []string{"doctor", repo, "--json"})
	if !strings.Contains(stdout, `"discovered"`) {
		t.Errorf("expected doctor JSON in stdout, got: %s", stdout)
	}
}

func TestRunCheckWritesOutputFile(t *testing.T) {
	repo := makeCheckRepo(t,
		"rules:\n  - id: deny-gen\n    kind: deny_write\n    paths: ['gen/**']\n    mode: warn\n    message: m\n")
	stdout, _ := runCommandWithOutputFile(t, "0.5.0-test", []string{"check", repo, "--json"})
	if !strings.Contains(stdout, `"decision"`) {
		t.Errorf("expected check JSON in stdout, got: %s", stdout)
	}
}

func TestRunCIWritesOutputFile(t *testing.T) {
	repo := makeCheckRepo(t,
		"rules:\n  - id: deny-gen\n    kind: deny_write\n    paths: ['gen/**']\n    mode: warn\n    message: m\n")
	initGitRepo(t, repo)
	if err := os.MkdirAll(filepath.Join(repo, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "src", "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "add", ".")
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add failed: %v\n%s", err, string(out))
	}
	stdout, _ := runCommandWithOutputFile(t, "0.5.0-test", []string{"ci", repo, "--staged", "--json"})
	if !strings.Contains(stdout, `"git"`) {
		t.Errorf("expected ci JSON in stdout, got: %s", stdout)
	}
}

func TestRunExplainWritesOutputFile(t *testing.T) {
	repo := makeCheckRepo(t,
		"rules:\n  - id: deny-gen\n    kind: deny_write\n    paths: ['gen/**']\n    mode: warn\n    message: m\n")
	stdout, _ := runCommandWithOutputFile(t, "0.5.0-test", []string{"explain", repo, "--json"})
	if !strings.Contains(stdout, `"decision"`) {
		t.Errorf("expected explain JSON in stdout, got: %s", stdout)
	}
}

func TestRunFixWritesOutputFile(t *testing.T) {
	repo := makeCheckRepo(t,
		"rules:\n  - id: deny-gen\n    kind: deny_write\n    paths: ['gen/**']\n    mode: warn\n    message: m\n")
	stdout, _ := runCommandWithOutputFile(t, "0.5.0-test", []string{"fix", repo, "--json"})
	if !strings.Contains(stdout, `"summary"`) {
		t.Errorf("expected fix JSON in stdout, got: %s", stdout)
	}
}

func TestRunPresetListWritesOutputFile(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	stdout, _ := runCommandWithOutputFile(t, "0.5.0-test", []string{"preset", "list", "--json"})
	if !strings.Contains(stdout, `"presets"`) {
		t.Errorf("expected preset list JSON in stdout, got: %s", stdout)
	}
}

func TestRunPresetShowWritesOutputFile(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	stdout, _ := runCommandWithOutputFile(t, "0.5.0-test", []string{"preset", "show", "default"})
	if !strings.Contains(stdout, "default") {
		t.Errorf("expected preset content in stdout, got: %s", stdout)
	}
}

func TestRunHookGenerateWritesOutputFile(t *testing.T) {
	stdout, _ := runCommandWithOutputFile(t, "0.5.0-test", []string{"hook", "generate", "git-pre-commit"})
	if !strings.Contains(stdout, "reconc ci") {
		t.Errorf("expected hook content in stdout, got: %s", stdout)
	}
}

func TestRunHookInstallWritesOutputFile(t *testing.T) {
	repo := t.TempDir()
	initGitRepo(t, repo)
	stdout, _ := runCommandWithOutputFile(t, "0.5.0-test", []string{"hook", "install", "git-pre-commit", repo})
	if !strings.Contains(stdout, "Installed git-pre-commit hook") {
		t.Errorf("expected hook install summary in stdout, got: %s", stdout)
	}
}

func TestRunHookClaimWritesOutputFile(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	stdout, _ := runCommandWithOutputFile(t, "0.5.0-test", []string{"hook", "claim", repo, "ci-green", "--session", "session-1", "--json"})
	if !strings.Contains(stdout, `"claim"`) {
		t.Errorf("expected hook claim JSON in stdout, got: %s", stdout)
	}
}

func TestRunStatusWritesOutputFile(t *testing.T) {
	repo := makeCheckRepo(t,
		"rules:\n  - id: deny-gen\n    kind: deny_write\n    paths: ['gen/**']\n    mode: warn\n    message: m\n")
	stdout, _ := runCommandWithOutputFile(t, "0.5.0-test", []string{"status", repo, "--json"})
	if !strings.Contains(stdout, `"healthy"`) {
		t.Errorf("expected status JSON in stdout, got: %s", stdout)
	}
}

func TestRunWhyTerseFitsBudget(t *testing.T) {
	repo := makeAssertRepo(t,
		"rules:\n  - id: terse-why\n    kind: deny_write\n    paths: ['src/**']\n    mode: block\n    message: |\n      line one\n      line two\n      line three\n      line four\n      line five\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"why", "terse-why", repo, "--terse"}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("why --terse: %v", err)
	}
	out := stdout.String()
	if strings.Contains(out, "line five") {
		t.Errorf("terse why should truncate after four lines, got: %s", out)
	}
	if approxTokens(out) >= 50 {
		t.Errorf("why --terse exceeded token budget: %d tokens\n%s", approxTokens(out), out)
	}
}

func TestRunNextFitsBudget(t *testing.T) {
	repo := makeCheckRepo(t,
		"rules:\n  - id: ci-green\n    kind: require_claim\n    when_paths: ['src/**']\n    claims: ['ci-green']\n    mode: block\n    message: m\n")
	var stdout, stderr bytes.Buffer
	err := Run([]string{"next", repo, "--write", "src/main.go"}, "0.5.0-test", &stdout, &stderr)
	if ExitCode(err) != 2 {
		t.Fatalf("next should return exit 2 on blocking remediation, got %v", err)
	}
	out := stdout.String()
	if !strings.Contains(out, "next: [blocking|require_claim] ci-green") {
		t.Errorf("unexpected next output: %s", out)
	}
	if approxTokens(out) >= 80 {
		t.Errorf("next exceeded token budget: %d tokens\n%s", approxTokens(out), out)
	}
}

func TestRunStartMinimalFitsBudget(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := makeAssertRepo(t,
		"rules:\n  - id: r1\n    kind: deny_write\n    paths: ['x']\n    mode: warn\n    message: m\n")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"start", repo, "--minimal"}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("start --minimal: %v", err)
	}
	out := stdout.String()
	if !strings.Contains(out, "status:") || !strings.Contains(out, "next:") || !strings.Contains(out, "more:") {
		t.Errorf("start --minimal missing compact lines:\n%s", out)
	}
	if approxTokens(out) >= 60 {
		t.Errorf("start --minimal exceeded token budget: %d tokens\n%s", approxTokens(out), out)
	}
}

func TestRunAuditTailCompactFitsBudget(t *testing.T) {
	repo := t.TempDir()
	appendCLIAuditRecords(t, repo, cliAuditRecord{
		timestamp: "2026-04-14T00:00:00Z", event: "check", decision: "block",
		violationCount: 1, blockingCount: 1, ruleIDs: []string{"r1"},
	})
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"audit", "tail", repo, "--compact"}, "0.5.0-test", &stdout, &stderr); err != nil {
		t.Fatalf("audit tail --compact: %v", err)
	}
	out := stdout.String()
	if !strings.Contains(out, "r1") {
		t.Errorf("compact audit output missing rule id: %s", out)
	}
	if approxTokens(out) >= 25 {
		t.Errorf("audit tail --compact exceeded token budget: %d tokens\n%s", approxTokens(out), out)
	}
}

var hiddenCompatibilityCommands = map[string]struct{}{
	"compile":         {},
	"grok":            {},
	"post-task-check": {},
}
