package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// A process cannot raise its priority again, so a worker that lowered it for
// one observation would judge every later tool call and Stop at that priority.
func TestOnlyAProcessThatEndsWithTheObservationLowersItsPriority(t *testing.T) {
	lowered := 0
	original := lowerObservationHookPriority
	lowerObservationHookPriority = func() { lowered++ }
	t.Cleanup(func() { lowerObservationHookPriority = original })
	repo := workingDirectoryRepo(t)
	payload, err := json.Marshal(map[string]interface{}{
		"session_id": "priority", "tool_name": "Read", "tool_input": map[string]string{"file_path": "README.md"},
	})
	if err != nil {
		t.Fatal(err)
	}
	request := fmt.Sprintf(`{"format_version":1,"type":"request","id":"1","event":"claude-post-tool-use","repo":%q,"payload":%s}`+"\n", repo, payload)
	var output bytes.Buffer
	if err := runHookWorker(nil, strings.NewReader(request), &output); err != nil || !strings.Contains(output.String(), `"id":"1"`) {
		t.Fatalf("worker = %v: %s", err, output.String())
	}
	if lowered != 0 {
		t.Fatal("an observation lowered the priority of the resident worker")
	}
	if _, stderr, code := runWithStdin(t, string(payload), "hook", "runtime", "claude-post-tool-use", repo); code != 0 || lowered != 1 {
		t.Fatalf("one-shot hook = %d %s, lowered %d times", code, stderr, lowered)
	}
	if _, _, _ = runWithStdin(t, string(payload), "hook", "runtime", "claude-pre-tool-use", repo); lowered != 1 {
		t.Fatal("a decision lowered the priority")
	}
}
