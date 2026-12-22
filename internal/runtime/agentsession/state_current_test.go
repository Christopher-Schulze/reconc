package agentsession

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

// TestLoadedStateIsCurrentExactlyWhenSavingChangesNothing compares the
// loader's report with the serialized state, which is what a save would write.
func TestLoadedStateIsCurrentExactlyWhenSavingChangesNothing(t *testing.T) {
	const sessionID = "current-state"
	cases := []struct {
		name string
		edit func(map[string]any)
	}{
		{name: "unchanged", edit: func(map[string]any) {}},
		{name: "unsorted reads", edit: func(state map[string]any) { state["read_paths"] = []string{"b.go", "a.go"} }},
		{name: "duplicate writes", edit: func(state map[string]any) { state["write_paths"] = []string{"a.go", "a.go"} }},
		{name: "missing reads", edit: func(state map[string]any) { delete(state, "read_paths") }},
		{name: "null commands", edit: func(state map[string]any) { state["commands"] = nil }},
		{name: "untrimmed command", edit: func(state map[string]any) { state["commands"] = []string{" go test"} }},
		{name: "epoch without write", edit: func(state map[string]any) { state["write_epochs"] = map[string]uint64{"other.go": 2} }},
		{name: "write without any epoch", edit: func(state map[string]any) {
			delete(state, "write_epochs")
			delete(state, "evidence_epoch")
		}},
		{name: "missing session", edit: func(state map[string]any) { delete(state, "session_id") }},
		{name: "missing root", edit: func(state map[string]any) { delete(state, "repo_root") }},
		{name: "missing report", edit: func(state map[string]any) { delete(state, "report_path") }},
		{name: "unclean root", edit: func(state map[string]any) { state["repo_root"] = state["repo_root"].(string) + "/" }},
		{name: "unclean report", edit: func(state map[string]any) { state["report_path"] = "/." + state["report_path"].(string) }},
		{name: "overflow reason without overflow", edit: func(state map[string]any) { state["evidence_overflow_reason"] = "commands" }},
		{name: "wrong result bytes", edit: func(state map[string]any) { state["command_result_bytes"] = 1 }},
		{name: "unnormalized runtime", edit: func(state map[string]any) { state["runtime"] = " Claude " }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, repo := withStateRoot(t)
			root, err := ResolveRepoRoot(repo)
			if err != nil {
				t.Fatal(err)
			}
			state := emptyState(root, sessionID)
			state.ReadPaths = []string{"a.go", "b.go"}
			state.WritePaths = []string{"a.go"}
			state.WriteEpochs = map[string]uint64{"a.go": 1}
			state.EvidenceEpoch = 1
			state.Commands = []string{"go test ./..."}
			state = AppendCommandResult(state, CommandResult{Command: "go test ./...", Outcome: "success"})
			body, err := marshalStateDeterministic(state)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal(body, &fields); err != nil {
				t.Fatal(err)
			}
			tc.edit(fields)
			// Decoding into the struct keeps the canonical field order, so the
			// stored bytes differ from a save only where a value differs.
			edited, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			var stored SessionState
			if err := json.Unmarshal(edited, &stored); err != nil {
				t.Fatal(err)
			}
			data, err := marshalWithoutHTMLEscape(stored)
			if err != nil {
				t.Fatal(err)
			}
			loaded, current, err := decodeSessionStateCurrent(data, "state.json", root, sessionID, false)
			if err != nil {
				t.Fatal(err)
			}
			saved, err := marshalStateDeterministic(loaded)
			if err != nil {
				t.Fatal(err)
			}
			if want := bytes.Equal(saved, data); current != want {
				t.Fatalf("current=%t, saving leaves the bytes unchanged=%t\nstored=%s\nsaved=%s", current, want, data, saved)
			}
			if current != (tc.name == "unchanged") {
				t.Fatalf("current=%t for %q", current, tc.name)
			}
			if normalized := rebuildNormalizedSessionState(loaded); !reflect.DeepEqual(normalized, loaded) {
				t.Fatalf("loaded state is not normalized:\nloaded=%+v\nrebuilt=%+v", loaded, normalized)
			}
		})
	}
}

func TestEnsureSessionStateWritesOnlyChangedState(t *testing.T) {
	_, repo := withStateRoot(t)
	root, err := ResolveRepoRoot(repo)
	if err != nil {
		t.Fatal(err)
	}
	const sessionID = "ensure-current"
	if _, err := InitializeSessionState(repo, sessionID); err != nil {
		t.Fatal(err)
	}
	path := sessionStatePath(root, sessionID)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ensureSessionStateResolved(root, sessionID); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("an unchanged state was written again")
	}
	taint := evidenceTaint{Field: "commands", Limit: "items"}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	state, err := loadSessionStateResolved(root, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	applyEvidenceTaint(&state, taint)
	if err := persistEvidenceTaint(root, state); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureSessionStateResolved(root, sessionID); err != nil {
		t.Fatal(err)
	}
	tainted, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(body, tainted) || !strings.Contains(string(tainted), `"evidence_overflow":true`) {
		t.Fatalf("a taint applied while loading was not stored: %s", tainted)
	}
}
