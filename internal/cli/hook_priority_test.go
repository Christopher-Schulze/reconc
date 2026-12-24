//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

// A process cannot raise its priority again, so a worker that lowered it for
// one observation would judge every later tool call and Stop at that priority.
func TestHookWorkerKeepsItsPriorityAfterAnObservation(t *testing.T) {
	if os.Getenv("RECONC_TEST_WORKER_PRIORITY") != "" {
		repo := os.Getenv("RECONC_TEST_WORKER_PRIORITY")
		payload, err := json.Marshal(map[string]interface{}{
			"session_id": "priority", "tool_name": "Read", "tool_input": map[string]string{"file_path": "README.md"},
		})
		if err != nil {
			t.Fatal(err)
		}
		request := fmt.Sprintf(`{"format_version":1,"type":"request","id":"1","event":"claude-post-tool-use","repo":%q,"payload":%s}`+"\n", repo, payload)
		before, err := syscall.Getpriority(syscall.PRIO_PROCESS, 0)
		if err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		if err := runHookWorker(nil, strings.NewReader(request), &output); err != nil {
			t.Fatal(err)
		}
		after, err := syscall.Getpriority(syscall.PRIO_PROCESS, 0)
		if err != nil || after != before {
			t.Fatalf("worker priority went from %d to %d (%v): %s", before, after, err, output.String())
		}
		return
	}
	// A lowered priority would stay with every later test of this process.
	command := exec.Command(os.Args[0], "-test.run=^TestHookWorkerKeepsItsPriorityAfterAnObservation$")
	command.Env = append(os.Environ(), "RECONC_TEST_WORKER_PRIORITY="+workingDirectoryRepo(t))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}
