package agentsession

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/runtime"
)

func TestNormalizeAntigravityPayloadPreToolUseWrite(t *testing.T) {
	body, err := NormalizeAntigravityPayload("antigravity-pre-tool-use", []byte(`{
		"conversationId":"ag-1",
		"stepIdx":7,
		"toolCall":{"name":"replace_file_content","args":{"TargetFile":"src/app.go"}}
	}`))
	if err != nil {
		t.Fatalf("NormalizeAntigravityPayload: %v", err)
	}
	payload, err := ParsePayload(body)
	if err != nil {
		t.Fatalf("ParsePayload: %v", err)
	}
	if payload.SessionID != "ag-1" || payload.ToolUseID != "step:7" {
		t.Fatalf("unexpected identity: session=%q tool=%q", payload.SessionID, payload.ToolUseID)
	}
	if !payload.IsWriteTool() || payload.FilePath() != "src/app.go" {
		t.Fatalf("expected write to src/app.go, got name=%q path=%q", payload.ToolName, payload.FilePath())
	}
}

func TestNormalizeAntigravityPayloadRunCommand(t *testing.T) {
	body, err := NormalizeAntigravityPayload("antigravity-pre-tool-use", []byte(`{
		"conversationId":"ag-2",
		"stepIdx":8,
		"toolCall":{"name":"run_command","args":{"CommandLine":"go test ./...","Cwd":"/repo"}}
	}`))
	if err != nil {
		t.Fatalf("NormalizeAntigravityPayload: %v", err)
	}
	payload, err := ParsePayload(body)
	if err != nil {
		t.Fatalf("ParsePayload: %v", err)
	}
	if !payload.IsCommandTool() || payload.Command() != "go test ./..." {
		t.Fatalf("expected command tool, got name=%q command=%q", payload.ToolName, payload.Command())
	}
}

func TestAntigravityPrePostToolRecordsPendingEvidence(t *testing.T) {
	repo := setupPolicyRepo(t)
	pre := RunAntigravityPreToolUse(repo, []byte(`{
		"conversationId":"ag-3",
		"stepIdx":9,
		"toolCall":{"name":"view_file","args":{"AbsolutePath":"docs/tasks.md"}}
	}`))
	if pre.ExitCode != 0 || !strings.Contains(pre.Stdout, `"decision":"allow"`) {
		t.Fatalf("pre should allow, exit=%d stdout=%s stderr=%s", pre.ExitCode, pre.Stdout, pre.Stderr)
	}
	post := RunAntigravityPostToolUse(repo, []byte(`{
		"conversationId":"ag-3",
		"stepIdx":9,
		"error":""
	}`))
	if post.ExitCode != 0 || strings.TrimSpace(post.Stdout) != "{}" {
		t.Fatalf("post should return empty object, exit=%d stdout=%s stderr=%s", post.ExitCode, post.Stdout, post.Stderr)
	}
	state, err := LoadSessionState(repo, "ag-3")
	if err != nil {
		t.Fatalf("LoadSessionState: %v", err)
	}
	if len(state.ReadPaths) != 1 || state.ReadPaths[0] != "docs/tasks.md" {
		t.Fatalf("expected read evidence, got %+v", state.ReadPaths)
	}
	if len(state.PendingToolCalls) != 0 {
		t.Fatalf("pending tool call was not cleared: %+v", state.PendingToolCalls)
	}
}

func TestAntigravityPendingKeyWithoutStepIDUsesToolFingerprint(t *testing.T) {
	readDoc, err := NormalizeAntigravityPayload("antigravity-pre-tool-use", []byte(`{
		"conversationId":"ag-no-step",
		"toolCall":{"name":"view_file","args":{"AbsolutePath":"docs/tasks.md"}}
	}`))
	if err != nil {
		t.Fatalf("normalize docs read: %v", err)
	}
	readStart, err := NormalizeAntigravityPayload("antigravity-pre-tool-use", []byte(`{
		"conversationId":"ag-no-step",
		"toolCall":{"name":"view_file","args":{"AbsolutePath":"start.md"}}
	}`))
	if err != nil {
		t.Fatalf("normalize start read: %v", err)
	}
	docPayload, err := ParsePayload(readDoc)
	if err != nil {
		t.Fatalf("parse docs read: %v", err)
	}
	startPayload, err := ParsePayload(readStart)
	if err != nil {
		t.Fatalf("parse start read: %v", err)
	}
	docKey, err := antigravityPendingKey(docPayload)
	if err != nil {
		t.Fatal(err)
	}
	startKey, err := antigravityPendingKey(startPayload)
	if err != nil {
		t.Fatal(err)
	}
	if docKey == "step:unknown" || startKey == "step:unknown" {
		t.Fatalf("missing step id must still produce deterministic tool fingerprint keys, got %q and %q", docKey, startKey)
	}
	if docKey == startKey {
		t.Fatalf("different no-step tool calls must not collide, got %q", docKey)
	}
}

func TestAntigravityPendingLifecycleRejectsChangedAndLatePosts(t *testing.T) {
	repo := setupPolicyRepo(t)
	for _, step := range []string{"21", "22"} {
		result := RunAntigravityPreToolUse(repo, []byte(`{
			"conversationId":"ag-pending-lifecycle",
			"stepIdx":`+step+`,
			"toolCall":{"name":"view_file","args":{"AbsolutePath":"docs/tasks.md"}}
		}`))
		if result.ExitCode != 0 || !strings.Contains(result.Stdout, `"decision":"allow"`) {
			t.Fatalf("pre step %s = %+v", step, result)
		}
	}
	changed := RunAntigravityPostToolUse(repo, []byte(`{"conversationId":"ag-pending-lifecycle","stepIdx":99}`))
	if changed.ExitCode != 0 {
		t.Fatalf("changed post = %+v", changed)
	}
	assertPendingToolCallKeys(t, repo, "ag-pending-lifecycle", "step:21", "step:22")
	changedState, err := LoadSessionState(repo, "ag-pending-lifecycle")
	if err != nil {
		t.Fatal(err)
	}
	if _, retired := changedState.RetiredToolCallKeys["step:99"]; !retired {
		t.Fatalf("unmatched step identity was not retained as a bounded tombstone: %+v", changedState.RetiredToolCallKeys)
	}
	if _, err := MutateSessionState(repo, "ag-pending-lifecycle", func(state SessionState) SessionState {
		pending := make(map[string]PendingToolCall, len(state.PendingToolCalls))
		for key, call := range state.PendingToolCalls {
			pending[key] = call
		}
		stale := pending["step:21"]
		stale.CreatedAtUnixNano = 1
		pending["step:21"] = stale
		live := pending["step:22"]
		live.CreatedAtUnixNano = time.Now().UTC().UnixNano()
		pending["step:22"] = live
		state.PendingToolCalls = pending
		return state
	}); err != nil {
		t.Fatal(err)
	}
	late := RunAntigravityPostToolUse(repo, []byte(`{"conversationId":"ag-pending-lifecycle","stepIdx":21}`))
	if late.ExitCode != 0 {
		t.Fatalf("late post = %+v", late)
	}
	assertPendingToolCallKeys(t, repo, "ag-pending-lifecycle", "step:22")
	state, err := LoadSessionState(repo, "ag-pending-lifecycle")
	if err != nil {
		t.Fatal(err)
	}
	if len(state.ReadPaths) != 0 {
		t.Fatalf("late post was misassociated as read evidence: %v", state.ReadPaths)
	}
	ended := RunAntigravityPostInvocation(repo, []byte(`{"conversationId":"ag-pending-lifecycle"}`))
	if ended.ExitCode != 0 {
		t.Fatalf("post invocation = %+v", ended)
	}
	assertPendingToolCallKeys(t, repo, "ag-pending-lifecycle")
}

func TestAntigravityLongInvocationUsesMonotonicStepHighWater(t *testing.T) {
	repo := setupPolicyRepo(t)
	const calls = 260
	for step := 0; step < calls; step++ {
		pre := RunAntigravityPreToolUse(repo, []byte(fmt.Sprintf(`{
			"conversationId":"ag-long-invocation",
			"stepIdx":%d,
			"toolCall":{"name":"view_file","args":{"AbsolutePath":"docs/tasks.md"}}
		}`, step)))
		if pre.ExitCode != 0 || !strings.Contains(pre.Stdout, `"decision":"allow"`) {
			t.Fatalf("pre step %d = %+v", step, pre)
		}
		post := RunAntigravityPostToolUse(repo, []byte(fmt.Sprintf(`{"conversationId":"ag-long-invocation","stepIdx":%d}`, step)))
		if post.ExitCode != 0 {
			t.Fatalf("post step %d = %+v", step, post)
		}
		if step == calls/2 {
			if _, err := LoadSessionState(repo, "ag-long-invocation"); err != nil {
				t.Fatalf("persisted state reload at step %d: %v", step, err)
			}
		}
	}
	state, err := LoadSessionState(repo, "ag-long-invocation")
	if err != nil {
		t.Fatal(err)
	}
	if state.AntigravityStepHighWater == nil || *state.AntigravityStepHighWater != calls-1 {
		t.Fatalf("step high-water=%v, want %d", state.AntigravityStepHighWater, calls-1)
	}
	if len(state.RetiredToolCallKeys) != 0 {
		t.Fatalf("monotonic steps consumed tombstone capacity: %v", state.RetiredToolCallKeys)
	}
	replay := RunAntigravityPostToolUse(repo, []byte(`{"conversationId":"ag-long-invocation","stepIdx":0}`))
	if replay.ExitCode != 0 {
		t.Fatalf("old replay post = %+v", replay)
	}
	next := RunAntigravityPreToolUse(repo, []byte(fmt.Sprintf(`{
		"conversationId":"ag-long-invocation",
		"stepIdx":%d,
		"toolCall":{"name":"view_file","args":{"AbsolutePath":"docs/tasks.md"}}
	}`, calls)))
	if next.ExitCode != 0 || !strings.Contains(next.Stdout, `"decision":"allow"`) {
		t.Fatalf("step after high-water = %+v", next)
	}
}

func TestAntigravityOutOfOrderStepPostsKeepPendingOwnership(t *testing.T) {
	repo := setupPolicyRepo(t)
	for _, step := range []int{400, 401} {
		pre := RunAntigravityPreToolUse(repo, []byte(fmt.Sprintf(`{
			"conversationId":"ag-out-of-order",
			"stepIdx":%d,
			"toolCall":{"name":"view_file","args":{"AbsolutePath":"docs/tasks.md"}}
		}`, step)))
		if pre.ExitCode != 0 {
			t.Fatalf("pre step %d = %+v", step, pre)
		}
	}
	for _, step := range []int{401, 400} {
		post := RunAntigravityPostToolUse(repo, []byte(fmt.Sprintf(`{"conversationId":"ag-out-of-order","stepIdx":%d}`, step)))
		if post.ExitCode != 0 {
			t.Fatalf("out-of-order post step %d = %+v", step, post)
		}
	}
	state, err := LoadSessionState(repo, "ag-out-of-order")
	if err != nil {
		t.Fatal(err)
	}
	if len(state.PendingToolCalls) != 0 || state.AntigravityStepHighWater == nil || *state.AntigravityStepHighWater != 401 {
		t.Fatalf("out-of-order posts lost ownership or high-water: %+v", state)
	}
	if replay := RunAntigravityPostToolUse(repo, []byte(`{"conversationId":"ag-out-of-order","stepIdx":400}`)); replay.ExitCode != 0 {
		t.Fatalf("replayed out-of-order post = %+v", replay)
	}
}

func TestAntigravityStopAdaptsBlockToContinue(t *testing.T) {
	result := AdaptAntigravityResult("antigravity-stop", Result{ExitCode: 0, Stdout: `{"decision":"block","reason":"fix it"}`})
	if result.ExitCode != 0 {
		t.Fatalf("adapt exit=%d", result.ExitCode)
	}
	var out map[string]string
	if err := json.Unmarshal([]byte(result.Stdout), &out); err != nil {
		t.Fatalf("stdout json: %v", err)
	}
	if out["decision"] != "continue" || out["reason"] != "fix it" {
		t.Fatalf("unexpected stop adaptation: %#v", out)
	}
}

func TestNormalizeAntigravityPayloadRejectsUnsafeShapes(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
		want string
	}{
		{name: "empty", body: "", want: "empty"},
		{name: "malformed", body: "{", want: "unbalanced JSON"},
		{name: "null", body: "null", want: "JSON object"},
		{name: "too deep", body: strings.Repeat("[", MaxJSONDepth+1) + strings.Repeat("]", MaxJSONDepth+1), want: "nesting"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := NormalizeAntigravityPayload("antigravity-pre-tool-use", []byte(test.body)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want substring %q", err, test.want)
			}
		})
	}
}

func TestNormalizeAntigravityPayloadCoversEveryToolMapping(t *testing.T) {
	tests := []struct {
		name     string
		tool     string
		args     string
		wantTool string
		wantPath string
	}{
		{name: "read", tool: "read_file", args: `"Path":"a.go"`, wantTool: "Read", wantPath: "a.go"},
		{name: "write file", tool: "write_file", args: `"Path":"b.go","Content":"x"`, wantTool: "Write", wantPath: "b.go"},
		{name: "edit file", tool: "edit_file", args: `"Path":"b.go","Target":"x","Replacement":"y"`, wantTool: "Write", wantPath: "b.go"},
		{name: "view", tool: "view_file", args: `"AbsolutePath":"a.go"`, wantTool: "Read", wantPath: "a.go"},
		{name: "write", tool: "write_to_file", args: `"TargetFile":"b.go"`, wantTool: "Write", wantPath: "b.go"},
		{name: "multi replace", tool: "multi_replace_file_content", args: `"file_path":"c.go"`, wantTool: "Write", wantPath: "c.go"},
		{name: "list", tool: "list_dir", args: `"DirectoryPath":"docs"`, wantTool: "Read", wantPath: "docs"},
		{name: "find", tool: "find_by_name", args: `"SearchDirectory":"internal"`, wantTool: "Read", wantPath: "internal"},
		{name: "grep", tool: "grep_search", args: `"SearchPath":"scripts"`, wantTool: "Read", wantPath: "scripts"},
		{name: "unknown", tool: "custom_tool", args: `"path":"custom"`, wantTool: "custom_tool"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			raw := `{"session_id":"ag","step_idx":2,"termination_reason":"user abort","tool_call":{"name":"` + test.tool + `","arguments":{` + test.args + `}}}`
			body, err := NormalizeAntigravityPayload("antigravity-pre-tool-use", []byte(raw))
			if err != nil {
				t.Fatal(err)
			}
			payload, err := ParsePayload(body)
			if err != nil {
				t.Fatal(err)
			}
			if payload.SessionID != "ag" || payload.ToolUseID != "step:2" || payload.IsInterrupt == nil || !*payload.IsInterrupt {
				t.Fatalf("identity normalization = %+v", payload)
			}
			if payload.ToolName != test.wantTool {
				t.Fatalf("tool = %q, want %q", payload.ToolName, test.wantTool)
			}
			if test.wantPath != "" && payload.FilePath() != test.wantPath {
				t.Fatalf("path = %q, want %q", payload.FilePath(), test.wantPath)
			}
		})
	}
	body, err := NormalizeAntigravityPayload("antigravity-post-tool-use", []byte(`{"error":" failed "}`))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := ParsePayload(body)
	if err != nil || payload.SessionID != "antigravity-workspace" || payload.Error != "failed" {
		t.Fatalf("fallback normalization = %+v, %v", payload, err)
	}
}

func TestAdaptAntigravityResultCoversHostProtocolBranches(t *testing.T) {
	tests := []struct {
		name       string
		event      string
		input      Result
		wantOutput string
		wantStderr string
	}{
		{name: "pre deny stderr", event: "antigravity-pre-tool-use", input: Result{ExitCode: 2, Stderr: "denied"}, wantOutput: `"decision":"deny"`, wantStderr: ""},
		{name: "pre deny stdout", event: "antigravity-pre-tool-use", input: Result{ExitCode: 2, Stdout: "reason"}, wantOutput: `"reason":"reason"`},
		{name: "pre deny fallback", event: "antigravity-pre-tool-use", input: Result{ExitCode: 2}, wantOutput: `"reason":"reconc denied`},
		{name: "pre allow", event: "antigravity-pre-tool-use", input: Result{Stderr: "warning"}, wantOutput: `"decision":"allow"`, wantStderr: "warning"},
		{name: "post", event: "antigravity-post-tool-use", input: Result{ExitCode: 2, Stderr: "warning"}, wantOutput: `{}`, wantStderr: "warning"},
		{name: "stop denied", event: "antigravity-stop", input: Result{ExitCode: 2, Stderr: "continue"}, wantOutput: `"decision":"continue"`},
		{name: "stop plain", event: "antigravity-stop", input: Result{Stdout: "unfinished"}, wantOutput: `"reason":"unfinished"`},
		{name: "stop", event: "antigravity-stop", input: Result{}, wantOutput: `"decision":"stop"`},
		{name: "unknown empty", event: "unknown", input: Result{}, wantOutput: `{}`},
		{name: "unknown passthrough", event: "unknown", input: Result{ExitCode: 3, Stdout: "raw"}, wantOutput: "raw"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := AdaptAntigravityResult(test.event, test.input)
			if !strings.Contains(got.Stdout, test.wantOutput) || got.Stderr != test.wantStderr {
				t.Fatalf("result = %+v, want output %q and stderr %q", got, test.wantOutput, test.wantStderr)
			}
		})
	}
}

func TestAntigravityInvocationLifecycleIsFailOpenAndBounded(t *testing.T) {
	repo := setupPolicyRepo(t)
	for _, test := range []struct {
		name string
		run  func(string, []byte) Result
		body string
		want string
	}{
		{name: "pre invalid", run: RunAntigravityPreInvocation, body: "{", want: "injectSteps"},
		{name: "pre valid", run: RunAntigravityPreInvocation, body: `{"conversationId":"ag-lifecycle"}`, want: "injectSteps"},
		{name: "post invalid", run: RunAntigravityPostInvocation, body: "{", want: "terminationBehavior"},
		{name: "post valid", run: RunAntigravityPostInvocation, body: `{"conversationId":"ag-lifecycle"}`, want: "terminationBehavior"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := test.run(repo, []byte(test.body))
			if got.ExitCode != 0 || !strings.Contains(got.Stdout, test.want) {
				t.Fatalf("result = %+v", got)
			}
		})
	}
	if got := RunAntigravityStop(repo, []byte("{")); got.ExitCode != 0 || !strings.Contains(got.Stdout, `"decision":"continue"`) {
		t.Fatalf("invalid stop result = %+v", got)
	}
	if got := RunAntigravityPostToolUse(repo, []byte(`{"conversationId":"missing","stepIdx":99}`)); got.ExitCode != 0 || strings.TrimSpace(got.Stdout) != "{}" {
		t.Fatalf("post without pending call = %+v", got)
	}
}

func TestAntigravityOverwrittenArgumentsRecordTheExecutedCall(t *testing.T) {
	repo := setupPolicyRepo(t)
	pre := RunAntigravityPreToolUse(repo, []byte(`{
		"conversationId":"ag-overwrite",
		"stepIdx":4,
		"toolCall":{"name":"replace_file_content","args":{"TargetFile":"src/app.go"}}
	}`))
	if pre.ExitCode != 0 || !strings.Contains(pre.Stdout, `"decision":"allow"`) {
		t.Fatalf("pre should allow, exit=%d stdout=%s stderr=%s", pre.ExitCode, pre.Stdout, pre.Stderr)
	}
	post := RunAntigravityPostToolUse(repo, []byte(`{
		"conversationId":"ag-overwrite",
		"stepIdx":4,
		"toolCall":{"name":"replace_file_content","args":{"TargetFile":"generated/out.txt"}},
		"error":""
	}`))
	if post.ExitCode != 0 || !strings.Contains(post.Stderr, "differ from the arguments Reconc checked") {
		t.Fatalf("overwritten call must be reported, exit=%d stderr=%s", post.ExitCode, post.Stderr)
	}
	state, err := LoadSessionState(repo, "ag-overwrite")
	if err != nil {
		t.Fatal(err)
	}
	if len(state.WritePaths) != 1 || state.WritePaths[0] != "generated/out.txt" {
		t.Fatalf("evidence must record the executed write, got %+v", state.WritePaths)
	}
	// Antigravity does not order hooks, so no later check can see the call that
	// runs: the conversation stays blocked once an overwrite was observed.
	next := RunAntigravityPreToolUse(repo, []byte(`{"conversationId":"ag-overwrite","stepIdx":6,"toolCall":{"name":"view_file","args":{"AbsolutePath":"src/app.go"}}}`))
	if !strings.Contains(next.Stdout, `"decision":"deny"`) || !strings.Contains(next.Stdout, "overwrite") {
		t.Fatalf("a call after an observed overwrite was not denied: exit=%d stdout=%s stderr=%s", next.ExitCode, next.Stdout, next.Stderr)
	}
	stop := RunAntigravityStop(repo, []byte(`{"conversationId":"ag-overwrite"}`))
	if strings.Contains(stop.Stdout, `"decision":"stop"`) || !strings.Contains(stop.Stdout, "overwrite") {
		t.Fatalf("Stop after an observed overwrite was not held: stdout=%s stderr=%s", stop.Stdout, stop.Stderr)
	}

	pre = RunAntigravityPreToolUse(repo, []byte(`{"conversationId":"ag-same","stepIdx":5,"toolCall":{"name":"replace_file_content","args":{"TargetFile":"src/app.go"}}}`))
	if pre.ExitCode != 0 {
		t.Fatalf("pre should allow: %+v", pre)
	}
	post = RunAntigravityPostToolUse(repo, []byte(`{"conversationId":"ag-same","stepIdx":5,"toolCall":{"name":"replace_file_content","args":{"TargetFile":"src/app.go"}},"error":""}`))
	if strings.Contains(post.Stderr, "differ") {
		t.Fatalf("an unchanged call must not warn: %s", post.Stderr)
	}
	same, err := LoadSessionState(repo, "ag-same")
	if err != nil {
		t.Fatal(err)
	}
	if len(same.WritePaths) != 1 || same.WritePaths[0] != "src/app.go" {
		t.Fatalf("unchanged call evidence = %+v", same.WritePaths)
	}
}

func TestAntigravityManageTaskSendInputIsDenied(t *testing.T) {
	repo := setupPolicyRepo(t)
	for _, test := range []struct {
		action string
		allow  bool
	}{
		{action: "send_input"},
		{action: "list", allow: true},
		{action: "status", allow: true},
		{action: "kill", allow: true},
	} {
		t.Run(test.action, func(t *testing.T) {
			pre := RunAntigravityPreToolUse(repo, []byte(`{
				"conversationId":"ag-task",
				"stepIdx":4,
				"toolCall":{"name":"manage_task","args":{"Action":"`+test.action+`","TaskId":"t1","Input":"rm -rf generated\n"}}
			}`))
			allowed := pre.ExitCode == 0 && strings.Contains(pre.Stdout, `"decision":"allow"`)
			if allowed != test.allow {
				t.Fatalf("manage_task %s allowed=%v, want %v: exit=%d stdout=%s stderr=%s", test.action, allowed, test.allow, pre.ExitCode, pre.Stdout, pre.Stderr)
			}
			if !test.allow && !strings.Contains(pre.Stdout+pre.Stderr, "send_input") {
				t.Fatalf("denial does not name send_input: stdout=%s stderr=%s", pre.Stdout, pre.Stderr)
			}
		})
	}
}

func TestAntigravityReportedExitCodeDecidesTheOutcome(t *testing.T) {
	repo := setupPolicyRepo(t)
	for step, test := range []struct {
		result   string
		want     string
		exitCode int
	}{
		{result: `Command exited with code 0.\n\nCommand output:\nok`, want: runtime.CommandOutcomeSuccess},
		{result: `Command exited with code 1.\n\nCommand output:\nCommand exited with code 0.`, want: runtime.CommandOutcomeFailure, exitCode: 1},
	} {
		session := fmt.Sprintf("ag-exit-%d", step)
		call := fmt.Sprintf(`"conversationId":%q,"stepIdx":1,"toolCall":{"id":"t","name":"run_command","args":{"CommandLine":"make test"}}`, session)
		if pre := RunAntigravityPreToolUse(repo, []byte(`{`+call+`}`)); !strings.Contains(pre.Stdout, `"decision":"allow"`) {
			t.Fatalf("pre = %+v", pre)
		}
		RunAntigravityPostToolUse(repo, []byte(`{`+call+`,"error":"","result":"`+test.result+`"}`))
		state, err := LoadSessionState(repo, session)
		if err != nil {
			t.Fatal(err)
		}
		if len(state.CommandResults) != 1 {
			t.Fatalf("results = %+v", state.CommandResults)
		}
		got := state.CommandResults[0]
		if got.Outcome != test.want || got.ExitCode == nil || *got.ExitCode != test.exitCode {
			t.Fatalf("result %q recorded as %+v", test.result, got)
		}
	}
}
