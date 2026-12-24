package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// A read outside the repository is no evidence. It must not end the session.
func TestRelativeReadOutsideTheRepositoryLeavesTheSessionUsable(t *testing.T) {
	for _, linked := range []bool{false, true} {
		repo := workingDirectoryRepo(t)
		path := "../elsewhere.go"
		if linked {
			if err := os.Symlink(t.TempDir(), filepath.Join(repo, "linked")); err != nil {
				t.Skip(err)
			}
			path = "linked/elsewhere.go"
		}
		// The host reports no directory, so the path is one below the root.
		read := `{"session_id":"s","tool_name":"Read","tool_use_id":"r","tool_input":{"file_path":"` + path + `"},"tool_response":{"type":"text"}}`
		if _, stderr, code := runWithStdin(t, read, "hook", "runtime", "claude-post-tool-use", repo); code != 0 || stderr != "" {
			t.Fatalf("read: code=%d stderr=%s", code, stderr)
		}
		for route, body := range map[string]string{
			"claude-pre-tool-use": `{"session_id":"s","tool_name":"Bash","tool_use_id":"b","tool_input":{"command":"ls"}}`,
			"claude-stop":         `{"session_id":"s","stop_hook_active":false}`,
		} {
			if stdout, stderr, code := runWithStdin(t, body, "hook", "runtime", route, repo); code != 0 || stdout != "" {
				t.Fatalf("%s after a read of %s: code=%d stdout=%s stderr=%s", route, path, code, stdout, stderr)
			}
		}
	}
}
