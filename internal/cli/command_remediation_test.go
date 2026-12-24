package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

func TestCommandRemediationRecordsSessionEvidence(t *testing.T) {
	const command = `printf '%s\n' 'two words' "it's exact" '$HOME; false' | cat`
	for _, kind := range []string{"require_command_success", "require_command"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv(agentsession.StateRootEnv, filepath.Join(t.TempDir(), "state"))
			repo := makeCheckRepo(t, fmt.Sprintf("rules:\n  - id: command-gate\n    kind: %s\n    when_paths: ['source.go']\n    commands: [%q]\n    mode: block\n    message: verification required\n", kind, command))
			repo, err := filepath.EvalSymlinks(repo)
			if err != nil {
				t.Fatal(err)
			}
			initGitRepo(t, repo)
			gitCommand(t, repo, "add", ".")
			gitCommand(t, repo, "commit", "-m", "fixture")
			payload := []byte(`{"session_id":"command-remediation"}`)
			if result := agentsession.RunSessionStart(repo, payload); result.ExitCode != 0 {
				t.Fatalf("start: %+v", result)
			}
			writeCommandRemediationSource(t, repo, "first")
			process := shellCommand(command)
			process.Dir = repo
			output, err := process.CombinedOutput()
			if err != nil {
				t.Fatalf("direct command: %v: %s", err, output)
			}
			body, err := json.Marshal(map[string]any{"session_id": "command-remediation", "tool_name": "Bash", "tool_input": map[string]string{"command": command}, "tool_response": string(output)})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, code := runWithStdin(t, string(body), "hook", "runtime", "codex-post-tool-use", repo); code != 0 {
				t.Fatal("observation failed")
			}
			state, err := agentsession.LoadSessionState(repo, "command-remediation")
			if err != nil || len(state.Commands) != 0 || len(state.CommandResults) != 0 {
				t.Fatalf("untrusted output qualified: %+v %v", state, err)
			}
			stop := agentsession.RunStop(repo, payload)
			if !strings.Contains(stop.Stdout, "block") || !strings.Contains(stop.Stdout, "reconc exec") {
				t.Fatalf("Stop omitted executable evidence route: %+v", stop)
			}
			var stdout, stderr bytes.Buffer
			if err := Run([]string{"next", repo, "--write", "source.go", "--json"}, "test", &stdout, &stderr); ExitCode(err) != 2 {
				t.Fatalf("Next: %v %s", err, &stdout)
			}
			var remediation runtime.Remediation
			if err := json.Unmarshal(stdout.Bytes(), &remediation); err != nil {
				t.Fatal(err)
			}
			want := []string{"reconc", "exec", repo, "--shell", "--", command}
			if len(remediation.Actions) != 1 || remediation.Actions[0].Kind != runtime.ActionKindArgv || !reflect.DeepEqual(remediation.Actions[0].Argv, want) || remediation.Actions[0].Cwd != repo {
				t.Fatalf("wrong evidence action: %+v", remediation)
			}
			var stopResponse struct {
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal([]byte(stop.Stdout), &stopResponse); err != nil || !strings.Contains(stopResponse.Reason, remediation.RecommendedAction) {
				t.Fatalf("Stop and Next guidance diverged: %v Stop=%s Next=%+v", err, stop.Stdout, remediation)
			}
			stdout.Reset()
			stderr.Reset()
			if err := Run(remediation.Actions[0].Argv[1:], "test", &stdout, &stderr); err != nil || stdout.String() != string(output) {
				t.Fatalf("action changed shell semantics: %v stdout=%q want=%q stderr=%s", err, &stdout, output, &stderr)
			}
			if result := agentsession.RunStop(repo, payload); result.ExitCode != 0 || result.Stdout != "" {
				t.Fatalf("real exec success did not release Stop: %+v", result)
			}
			writeCommandRemediationSource(t, repo, "second")
			result := agentsession.RunStop(repo, payload)
			if kind == "require_command_success" && !strings.Contains(result.Stdout, "block") {
				t.Fatalf("stale success passed: %+v", result)
			}
			if kind == "require_command" && (result.ExitCode != 0 || result.Stdout != "") {
				t.Fatalf("presence-only ordering changed: %+v", result)
			}
		})
	}
}

func writeCommandRemediationSource(t *testing.T, repo, value string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, "source.go"), []byte("package example\n// "+value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if result := recordTestToolUse(repo, []byte(`{"session_id":"command-remediation","tool_name":"Write","tool_input":{"file_path":"source.go"}}`)); result.ExitCode != 0 {
		t.Fatalf("write: %+v", result)
	}
}

func TestCommandRemediationRetainsTrustedHostOutcomes(t *testing.T) {
	for _, host := range []string{"claude", "codex"} {
		t.Run(host, func(t *testing.T) {
			t.Setenv(agentsession.StateRootEnv, filepath.Join(t.TempDir(), "state"))
			repo := makeCheckRepo(t, "rules:\n  - id: command-gate\n    kind: require_command_success\n    when_paths: ['source.go']\n    commands: ['go version']\n    mode: block\n    message: verification required\n")
			initGitRepo(t, repo)
			gitCommand(t, repo, "add", ".")
			gitCommand(t, repo, "commit", "-m", "fixture")
			payload := []byte(`{"session_id":"command-remediation"}`)
			if result := agentsession.RunSessionStart(repo, payload); result.ExitCode != 0 {
				t.Fatalf("start: %+v", result)
			}
			writeCommandRemediationSource(t, repo, "trusted")
			process := shellCommand("go version")
			process.Dir = repo
			output, err := process.CombinedOutput()
			if err != nil {
				t.Fatalf("real command: %v %s", err, output)
			}
			body, err := json.Marshal(map[string]any{"session_id": "command-remediation", "tool_name": "Bash", "tool_input": map[string]string{"command": "go version"}, "tool_response": map[string]any{"stdout": string(output), "exit_code": process.ProcessState.ExitCode()}})
			if err != nil {
				t.Fatal(err)
			}
			if _, stderr, code := runWithStdin(t, string(body), "hook", "runtime", host+"-post-tool-use", repo); code != 0 {
				t.Fatalf("trusted observation: %d %s", code, stderr)
			}
			if result := agentsession.RunStop(repo, payload); result.ExitCode != 0 || result.Stdout != "" {
				t.Fatalf("trusted %s outcome no longer qualifies: %+v", host, result)
			}
		})
	}
}

func TestCommandRemediationKeepsStagedNextCandidateBinding(t *testing.T) {
	t.Setenv(agentsession.StateRootEnv, filepath.Join(t.TempDir(), "state"))
	repo := makeCheckRepo(t, "rules:\n  - id: command-gate\n    kind: require_command_success\n    when_paths: ['source.go']\n    commands: ['go version']\n    mode: block\n    message: verification required\n")
	repo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	initGitRepo(t, repo)
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".reconc/audit.jsonl\n.reconc/audit.jsonl.*\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitCommand(t, repo, "add", ".")
	gitCommand(t, repo, "commit", "-m", "fixture")
	if result := agentsession.RunSessionStart(repo, []byte(`{"session_id":"command-remediation"}`)); result.ExitCode != 0 {
		t.Fatalf("start: %+v", result)
	}
	writeCommandRemediationSource(t, repo, "staged")
	gitCommand(t, repo, "add", "source.go")
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"ci", repo, "--staged"}, "test", &stdout, &stderr); ExitCode(err) != 2 || !strings.Contains(stdout.String(), "exec "+repo+" --staged ") {
		t.Fatalf("untested staged content passed: %v %s", err, &stdout)
	}
	stdout.Reset()
	if err := Run([]string{"next", repo, "--json"}, "test", &stdout, &stderr); ExitCode(err) != 2 {
		t.Fatalf("persisted Next: %v %s", err, &stdout)
	}
	var remediation runtime.Remediation
	if err := json.Unmarshal(stdout.Bytes(), &remediation); err != nil {
		t.Fatal(err)
	}
	want := []string{"reconc", "exec", repo, "--staged", "--shell", "--", "go version"}
	if len(remediation.Actions) != 1 || !reflect.DeepEqual(remediation.Actions[0].Argv, want) || !strings.HasSuffix(remediation.RecommendedAction, "--shell -- 'go version'") {
		t.Fatalf("persisted Next lost staged contract: %+v", remediation)
	}
	stdout.Reset()
	if err := Run(remediation.Actions[0].Argv[1:], "test", &stdout, &stderr); err != nil {
		t.Fatalf("staged action: %v %s", err, &stderr)
	}
	if err := Run([]string{"ci", repo, "--staged"}, "test", &stdout, &stderr); err != nil {
		t.Fatalf("staged action did not qualify: %v %s", err, &stdout)
	}
	writeCommandRemediationSource(t, repo, "changed")
	gitCommand(t, repo, "add", "source.go")
	stdout.Reset()
	if err := Run([]string{"ci", repo, "--staged"}, "test", &stdout, &stderr); ExitCode(err) != 2 {
		t.Fatalf("changed candidate accepted old proof: %v %s", err, &stdout)
	}
	writeCommandRemediationSource(t, repo, "changed again")
	stdout.Reset()
	if err := Run([]string{"next", repo, "--json"}, "test", &stdout, &stderr); ExitCode(err) != 2 {
		t.Fatalf("next ignored the changed candidate: %v %s", err, &stdout)
	}
	remediation = runtime.Remediation{}
	if err := json.Unmarshal(stdout.Bytes(), &remediation); err != nil {
		t.Fatal(err)
	}
	want = []string{"reconc", "exec", repo, "--shell", "--", "go version"}
	if len(remediation.Actions) != 1 || !reflect.DeepEqual(remediation.Actions[0].Argv, want) {
		t.Fatalf("next must prove the worktree it judged: %+v", remediation)
	}
}

// The staged gate demands a worktree that equals the index, so a run that is
// bound to the present worktree content proves the commit. Nobody has to run
// the same tests a second time to commit.
func TestStagedGateAcceptsTestsOfTheSameContent(t *testing.T) {
	t.Setenv(agentsession.StateRootEnv, filepath.Join(t.TempDir(), "state"))
	repo := makeCheckRepo(t, "rules:\n  - id: command-gate\n    kind: require_command_success\n    when_paths: ['source.go']\n    commands: ['go version']\n    mode: block\n    message: verification required\n")
	initGitRepo(t, repo)
	gitCommand(t, repo, "add", ".")
	gitCommand(t, repo, "commit", "-m", "fixture")
	if result := agentsession.RunSessionStart(repo, []byte(`{"session_id":"command-remediation"}`)); result.ExitCode != 0 {
		t.Fatalf("start: %+v", result)
	}
	run := func(want int, args ...string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if err := Run(args, "test", &stdout, &stderr); ExitCode(err) != want {
			t.Fatalf("%v: %v\n%s%s", args, err, &stdout, &stderr)
		}
	}
	writeCommandRemediationSource(t, repo, "tested")
	gitCommand(t, repo, "add", "source.go")
	run(2, "ci", repo, "--staged")
	run(0, "exec", repo, "--", "go", "version")
	run(0, "ci", repo, "--staged")
	run(0, "done", repo)
	writeCommandRemediationSource(t, repo, "changed after the test")
	gitCommand(t, repo, "add", "source.go")
	run(2, "ci", repo, "--staged")
	writeCommandRemediationSource(t, repo, "tested")
	gitCommand(t, repo, "add", "source.go")
	run(0, "ci", repo, "--staged")
}
