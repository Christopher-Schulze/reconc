package agentsession

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"

	"reconc.dev/reconc/internal/runtime"
)

func normalizedPayload(t *testing.T, body []byte, err error) *HookPayload {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := ParsePayload(body)
	if err != nil {
		t.Fatalf("%v in %s", err, body)
	}
	return payload
}

func encoded(t *testing.T, value map[string]interface{}) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

const twoFilePatch = "*** Begin Patch\n*** Update File: a.txt\n@@\n-x\n+y\n*** Add File: b.txt\n+z\n*** End Patch\n"

func TestEveryPatchToolNamesItsFiles(t *testing.T) {
	repo, err := ResolveRepoRoot(setupStopBenchmarkRepo(t))
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, filepath.Join(repo, "sub", "x"), "x\n")
	copilot := func(name string, input interface{}) ([]byte, error) {
		return NormalizeGitHubCopilotPayload("copilot-pre-tool-use", encoded(t, map[string]interface{}{
			"hook_event_name": "PreToolUse", "session_id": "s", "timestamp": 1, "cwd": repo, "tool_name": name, "tool_input": input,
		}), repo)
	}
	zcode := func(field string) ([]byte, error) {
		return NormalizeZCodePayload("zcode-pre-tool-use", encoded(t, map[string]interface{}{
			"hook_event_name": "PreToolUse", "session_id": "s", "cwd": repo, "tool_name": "ApplyPatch", "tool_use_id": "1", "tool_input": map[string]interface{}{field: twoFilePatch},
		}), repo)
	}
	for name, normalize := range map[string]func() ([]byte, error){
		"copilot native text":   func() ([]byte, error) { return copilot("apply_patch", twoFilePatch) },
		"copilot native object": func() ([]byte, error) { return copilot("apply_patch", map[string]interface{}{"input": twoFilePatch}) },
		"copilot encoded object": func() ([]byte, error) {
			return copilot("apply_patch", string(encoded(t, map[string]interface{}{"patch": twoFilePatch})))
		},
		"copilot compatible event": func() ([]byte, error) { return copilot("Edit", twoFilePatch) },
		"zcode input":              func() ([]byte, error) { return zcode("input") },
		"zcode patch":              func() ([]byte, error) { return zcode("patch") },
		"zcode patchText":          func() ([]byte, error) { return zcode("patchText") },
	} {
		t.Run(name, func(t *testing.T) {
			body, err := normalize()
			payload := normalizedPayload(t, body, err)
			if payload.ToolName != "apply_patch" || !payload.IsWriteTool() || !slices.Equal(payload.FilePaths(), []string{"a.txt", "b.txt"}) {
				t.Fatalf("tool %s, files %v", payload.ToolName, payload.FilePaths())
			}
		})
	}
	input, err := dshPatchInput(encoded(t, map[string]interface{}{"input": twoFilePatch}), repo, filepath.Join(repo, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]interface{}
	if err := json.Unmarshal(input, &fields); err != nil {
		t.Fatal(err)
	}
	payload := &HookPayload{ToolName: "apply_patch", ToolInput: fields}
	if !slices.Equal(payload.FilePaths(), []string{"sub/a.txt", "sub/b.txt"}) {
		t.Fatalf("DSH files %v", payload.FilePaths())
	}
}

func TestOMPEditsNameEveryFile(t *testing.T) {
	repo, err := ResolveRepoRoot(setupStopBenchmarkRepo(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"web/a.ts", "web/deep/b.ts", "web/c.md"} {
		writeFixtureFile(t, filepath.Join(repo, path), "x\n")
	}
	pre := func(event, native, tool string, paths ...interface{}) *HookPayload {
		body, err := NormalizeOMPPayload(event, encoded(t, map[string]interface{}{
			"hook_event_name": native, "session_id": "s", "cwd": repo, "tool_name": tool, "tool_call_id": "1", "is_error": false,
			"tool_input": map[string]interface{}{"paths": paths}, "tool_response": map[string]interface{}{},
		}), repo)
		return normalizedPayload(t, body, err)
	}
	if edit := pre("omp-pre-tool-use", "tool_call", "edit", "a.txt", "b.txt"); !slices.Equal(edit.FilePaths(), []string{"a.txt", "b.txt"}) {
		t.Fatalf("edit files %v", edit.FilePaths())
	}
	for _, pattern := range []string{"web/**/*.ts", "web"} {
		edit := pre("omp-pre-tool-use", "tool_call", "ast_edit", pattern)
		for _, want := range []string{"web/a.ts", "web/deep/b.ts"} {
			if !edit.IsWriteTool() || !slices.Contains(edit.FilePaths(), filepath.Join(repo, want)) {
				t.Errorf("ast_edit of %s: files %v", pattern, edit.FilePaths())
			}
		}
	}
}

func TestCommandsWithoutAnEndAreNoSuccess(t *testing.T) {
	repo, err := ResolveRepoRoot(setupStopBenchmarkRepo(t))
	if err != nil {
		t.Fatal(err)
	}
	kimi := func(output string) *HookPayload {
		body, err := NormalizeKimiCodePayload("kimi-post-tool-use", encoded(t, map[string]interface{}{
			"hook_event_name": "PostToolUse", "session_id": "s", "cwd": repo, "tool_name": "Bash", "tool_call_id": "1",
			"tool_input": map[string]interface{}{"command": "make test"}, "tool_output": output,
		}), repo)
		return normalizedPayload(t, body, err)
	}
	antigravity := func(result string) *HookPayload {
		body, err := NormalizeAntigravityPayload("antigravity-post-tool-use", encoded(t, map[string]interface{}{
			"conversationId": "s", "stepIdx": 1, "result": result,
			"toolCall": map[string]interface{}{"name": "run_command", "args": map[string]interface{}{"CommandLine": "make test"}},
		}))
		return normalizedPayload(t, body, err)
	}
	claude := func(response map[string]interface{}) *HookPayload {
		return &HookPayload{ToolName: "Bash", ToolInput: map[string]interface{}{"command": "git diff --exit-code"}, ToolResponse: response}
	}
	background, err := ParsePayload(encoded(t, map[string]interface{}{"session_id": "s", "tool_name": "background_process", "tool_input": map[string]interface{}{"action": "start", "command": "npm publish"}}))
	if err != nil || background.Command() != "npm publish" || !background.IsCommandTool() {
		t.Fatalf("background_process: %v %+v", err, background)
	}
	for name, test := range map[string]struct {
		payload *HookPayload
		want    string
	}{
		"kimi finished":        {kimi("ok\n"), runtime.CommandOutcomeSuccess},
		"kimi moved":           {kimi("task_id: 7\nstatus: running\n\nstill working"), commandUnfinished},
		"kimi quotes a task":   {kimi("log\ntask_id: 7\nstatus: running\n"), runtime.CommandOutcomeSuccess},
		"antigravity finished": {antigravity("Command exited with code 0.\nok"), runtime.CommandOutcomeSuccess},
		"antigravity moved":    {antigravity("The command runs in the background."), commandUnfinished},
		"antigravity silent":   {antigravity(""), runtime.CommandOutcomeSuccess},
		"claude answer 1":      {claude(map[string]interface{}{"returnCodeInterpretation": "Files differ"}), runtime.CommandOutcomeFailure},
		"claude answer 0":      {claude(map[string]interface{}{"stdout": ""}), runtime.CommandOutcomeSuccess},
		"kilo background":      {background, commandUnfinished},
	} {
		if got := hostCommandOutcome(test.payload); got != test.want {
			t.Errorf("%s: %s, want %s", name, got, test.want)
		}
	}
}

func TestAKimiSubagentIsNotHeldForTheMainAgent(t *testing.T) {
	repo := setupStopBenchmarkRepo(t)
	root, err := ResolveRepoRoot(repo)
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, filepath.Join(root, ".reconc", "policy.lock.json"), "{broken")
	for agent, held := range map[string]bool{"": true, "main": true, "agent-7": false} {
		body, err := NormalizeKimiCodePayload("kimi-stop", encoded(t, map[string]interface{}{
			"hook_event_name": "Stop", "session_id": "session-" + agent, "cwd": root, "stop_hook_active": false, "agent_id": agent,
		}), root)
		if err != nil {
			t.Fatal(err)
		}
		result := AdaptKimiCodeResult("kimi-stop", RunStop(repo, body))
		if (result.ExitCode == 2) != held {
			t.Errorf("agent %q: exit %d, held %t wanted (%s)", agent, result.ExitCode, held, result.Stderr)
		}
	}
}
