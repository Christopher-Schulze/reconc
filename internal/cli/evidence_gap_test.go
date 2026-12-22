package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/runtime/agentsession"
)

// breakSessionState makes every state write of the session fail, as a full
// disk or a lost permission does, and returns the repair.
func (lab *contentLab) breakSessionState() func() {
	lab.t.Helper()
	report := lab.savedReport()
	path := filepath.Join(filepath.Dir(filepath.Dir(report)), "sessions", filepath.Base(report))
	if err := os.Rename(path, path+".kept"); err != nil {
		lab.t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		lab.t.Fatal(err)
	}
	return func() {
		lab.t.Helper()
		if err := os.Remove(path); err != nil {
			lab.t.Fatal(err)
		}
		if err := os.Rename(path+".kept", path); err != nil {
			lab.t.Fatal(err)
		}
	}
}

func (lab *contentLab) lostWrite(path string) string {
	lab.t.Helper()
	stdout, stderr, code := lab.hook("claude-post-tool-use", "PostToolUse", map[string]any{
		"tool_name": "Write", "tool_input": map[string]any{"file_path": path}, "tool_response": map[string]any{"success": true},
	})
	if code != 0 {
		lab.t.Fatalf("post-tool hook = %d: %s", code, stderr)
	}
	return stdout
}

func TestLostWriteIsJudgedAndNamed(t *testing.T) {
	lab := newContentLab(t)
	// Another session wrote the same file, so only this session's own record
	// says that it changed the file too.
	lab.session = "two"
	lab.start()
	lab.edit("src/a.txt", "from two\n")
	lab.session = "one"
	repair := lab.breakSessionState()
	lab.write("src/a.txt", "from one\n")
	first := lab.lostWrite("src/a.txt")
	if !strings.Contains(first, `"systemMessage":"Reconc: a Write result was not recorded because`) {
		t.Fatalf("the person was not told: %q", first)
	}
	if second := lab.lostWrite("src/a.txt"); second != "" {
		t.Fatalf("the same cause was reported twice: %q", second)
	}
	repair()

	stop := lab.stopText()
	if !strings.Contains(stop, `"decision":"block"`) || !strings.Contains(stop, "Not recorded: Write result") {
		t.Fatalf("Stop must judge the lost write and name it: %s", stop)
	}
	lab.bash(contentCheck, nil)
	lab.expect(true)
	state, err := agentsession.LoadSessionState(lab.repo, lab.session)
	if err != nil || len(state.EvidenceGaps) != 0 {
		t.Fatalf("a passing Stop must close the gap: %+v, %v", state.EvidenceGaps, err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(filepath.Dir(state.ReportPath)), "session-gaps", "*")); len(left) != 0 {
		t.Fatalf("merged markers remain: %v", left)
	}
}

func TestGapAloneNeverBlocks(t *testing.T) {
	lab := newContentLab(t)
	repair := lab.breakSessionState()
	stdout, stderr, _ := lab.hook("claude-post-tool-use", "PostToolUse", map[string]any{
		"tool_name": "Bash", "tool_input": map[string]any{"command": "ls"}, "tool_response": map[string]any{"stdout": ""},
	})
	if !strings.Contains(stdout, "a Bash result was not recorded") {
		t.Fatalf("lost command = %q %q", stdout, stderr)
	}
	repair()
	lab.expectStop(false, "pass")
}

func TestBrokenPermissionRequestIsDenied(t *testing.T) {
	lab := newContentLab(t)
	for _, event := range []string{"claude-permission-request", "codex-permission-request"} {
		stdout, stderr, code := runWithStdin(t, `{"broken`, "hook", "runtime", event, lab.repo)
		if code != 0 || !strings.Contains(stdout, `"behavior":"deny"`) {
			t.Errorf("%s = %d %q %q, want a denial object", event, code, stdout, stderr)
		}
	}
}
