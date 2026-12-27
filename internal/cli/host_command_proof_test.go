package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/hooks"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

// The README says for every agent whether its own test run is a proof. This
// sends one passing test run in the format of each agent and compares.
func TestTheREADMESaysWhichAgentsProveTheirTestRun(t *testing.T) {
	type fields = map[string]any
	const command = "sh test.sh"
	common := func(repo, event string, more fields) fields {
		call := fields{"hook_event_name": event, "session_id": "s", "cwd": repo, "tool_name": "Bash", "tool_use_id": "1", "tool_call_id": "1", "tool_input": fields{"command": command}}
		for key, value := range more {
			call[key] = value
		}
		return call
	}
	type delivery struct {
		route   string
		payload func(repo string) fields
	}
	plain := func(route, event string, more fields) delivery {
		return delivery{route, func(repo string) fields { return common(repo, event, more) }}
	}
	plugin := func(kind string) []delivery {
		return []delivery{plain(kind+"-post-tool-use", "", fields{"tool_response": fields{"exit_code": 0, "success": true}})}
	}
	antigravity := func(route string, more fields) delivery {
		return delivery{route, func(string) fields {
			call := fields{"conversationId": "s", "stepIdx": 1, "toolCall": fields{"name": "run_command", "args": fields{"CommandLine": command}}}
			for key, value := range more {
				call[key] = value
			}
			return call
		}}
	}
	dsh := fields{"agent_id": "a", "root_call_id": "1", "tool_name": "bash"}
	dshResult := fields{"agent_id": "a", "root_call_id": "1", "tool_name": "bash", "is_error": false, "result_observed": true}

	deliveries := map[string][]delivery{
		hooks.KindClaudeCode: {plain("claude-post-tool-use", "PostToolUse", fields{"tool_response": fields{"stdout": "ok", "stderr": "", "interrupted": false}})},
		hooks.KindCodex: {delivery{"codex-post-tool-use", func(repo string) fields {
			path := codexLog(t, codexRecord(repo, "1", command))
			return common(repo, "PostToolUse", fields{"tool_response": "ok", "transcript_path": path})
		}}},
		hooks.KindGitHubCopilot: {plain("copilot-post-tool-use", "PostToolUse", fields{"tool_result": fields{"result_type": "success", "text_result_for_llm": "ok"}})},
		hooks.KindCursor: {delivery{"cursor-post-tool-use", func(repo string) fields {
			return fields{"hook_event_name": "postToolUse", "conversation_id": "s", "generation_id": "g", "workspace_roots": []string{repo}, "tool_name": "Shell", "tool_use_id": "1", "tool_input": fields{"command": command}, "tool_output": `{"output":"ok","exitCode":0}`}
		}}},
		hooks.KindOpenCode:    plugin("opencode"),
		hooks.KindKilo:        plugin("kilo"),
		hooks.KindDevinCLI:    {plain("devin-pre-tool-use", "PreToolUse", fields{"tool_name": "exec", "prompt_id": "p"}), plain("devin-post-tool-use", "PostToolUse", fields{"tool_name": "exec", "prompt_id": "p", "tool_response": fields{"success": true, "output": "ok", "error": nil}})},
		hooks.KindAntigravity: {antigravity("antigravity-pre-tool-use", nil), antigravity("antigravity-post-tool-use", fields{"result": "Command exited with code 0.\nok", "error": ""})},
		hooks.KindGrok: {delivery{"grok-post-tool-use", func(repo string) fields {
			return fields{"hookEventName": "post_tool_use", "sessionId": "s", "workspaceRoot": repo, "toolName": "run_terminal_command", "toolUseId": "1", "toolInput": fields{"command": command}, "toolResult": "ok"}
		}}},
		hooks.KindKimiCode: {plain("kimi-post-tool-use", "PostToolUse", fields{"tool_output": "ok\n"})},
		hooks.KindOMP:      {plain("omp-post-tool-use", "tool_execution_end", fields{"tool_name": "bash", "is_error": false, "tool_response": fields{"exit_code": 0}})},
		hooks.KindDSH:      {plain("dsh-pre-tool-use", "tools/pre-execute", dsh), plain("dsh-post-tool-use", "tools/result", dshResult)},
		hooks.KindPi:       {plain("pi-post-tool-use", "tool_result", fields{"tool_name": "bash", "is_error": false, "tool_response": fields{"exit_code": 0}})},
		hooks.KindZCode:    {plain("zcode-post-tool-use", "PostToolUse", fields{"tool_response": fields{"stdout": "ok", "stderr": ""}})},
	}

	readme := readmeColumn(t, "Counts its test runs")
	for _, platform := range hooks.AgentPlatforms() {
		if len(deliveries[platform.Kind]) == 0 {
			t.Errorf("no test run in the format of %s", platform.DisplayName)
			continue
		}
		t.Run(platform.DisplayName, func(t *testing.T) {
			repo := newTask499ScenarioRepo(t, "rules:\n  - id: tests\n    kind: require_command_success\n    mode: block\n    when_paths: [\"**\"]\n    commands: [\""+command+"\"]\n    message: test\n", nil)
			for _, one := range deliveries[platform.Kind] {
				body, err := json.Marshal(one.payload(repo))
				if err != nil {
					t.Fatal(err)
				}
				out, diagnostic, code := runWithStdin(t, string(body), "hook", "runtime", one.route, repo)
				if code != 0 {
					t.Fatalf("%s refused the call: %s%s", one.route, out, diagnostic)
				}
			}
			state, err := agentsession.LoadSessionState(repo, "s")
			if err != nil {
				t.Fatal(err)
			}
			proven := false
			for _, result := range state.CommandResults {
				proven = proven || result.Command == command && result.Outcome == runtime.CommandOutcomeSuccess
			}
			want := "no, use `reconc exec`"
			if proven {
				want = "yes"
			}
			if got := readme[platform.DisplayName]; got != want {
				t.Errorf("README says %q, the program says %q", got, want)
			}
		})
	}
}

// ZCode documents no exit status. A run without one is neither a success nor a
// failure, so it must not cancel a proof that exists.
func TestAZCodeRunWithoutAnExitStatusHasNoResult(t *testing.T) {
	repo := newTask499ScenarioRepo(t, "rules:\n  - id: tests\n    kind: require_command_success\n    mode: block\n    when_paths: [\"**\"]\n    commands: [\"sh test.sh\"]\n    message: test\n", nil)
	for _, step := range []struct {
		name, response string
		hint           bool
		want           []string
	}{
		{"no status", `{"stdout":"ok"}`, true, nil},
		{"zero", `{"exitCode":0}`, false, []string{"success"}},
		{"no status after a proof", `{"stdout":"ok"}`, true, []string{"success"}},
		{"reported error", `{"error":"killed"}`, false, []string{"success", "failure"}},
		{"nonzero", `{"exitCode":3}`, false, []string{"success", "failure", "failure"}},
	} {
		body, err := json.Marshal(map[string]any{
			"hook_event_name": "PostToolUse", "session_id": "s", "cwd": repo, "tool_name": "Bash", "tool_use_id": step.name,
			"tool_input": map[string]any{"command": "sh test.sh"}, "tool_response": json.RawMessage(step.response),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, diagnostic, code := runWithStdin(t, string(body), "hook", "runtime", "zcode-post-tool-use", repo); code != 0 || strings.Contains(diagnostic, "use reconc exec") != step.hint {
			t.Fatalf("%s: %d %q", step.name, code, diagnostic)
		}
		state, err := agentsession.LoadSessionState(repo, "s")
		if err != nil {
			t.Fatal(err)
		}
		var outcomes []string
		for _, result := range state.CommandResults {
			outcomes = append(outcomes, result.Outcome)
		}
		if !slices.Equal(outcomes, step.want) {
			t.Fatalf("%s: outcomes %v, want %v", step.name, outcomes, step.want)
		}
	}
}

// readmeColumn reads one column of the agent table by the name in the first.
func readmeColumn(t *testing.T, title string) map[string]string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(cliSourceDirectory, "..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	column, values := -1, map[string]string{}
	for _, line := range strings.Split(string(text), "\n") {
		if !strings.HasPrefix(line, "| ") {
			column = -1
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for index := range cells {
			cells[index] = strings.TrimSpace(cells[index])
		}
		switch {
		case cells[0] == "Runtime":
			for index, cell := range cells {
				if cell == title {
					column = index
				}
			}
		case column >= 0 && column < len(cells):
			values[cells[0]] = cells[column]
		}
	}
	if len(values) == 0 {
		t.Fatalf("the README has no column %q", title)
	}
	return values
}
