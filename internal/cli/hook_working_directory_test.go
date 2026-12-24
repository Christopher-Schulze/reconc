package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/compiler"
)

func workingDirectoryRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("RECONC_HOME", t.TempDir())
	t.Setenv("RECONC_CLAUDE_STATE_DIR", t.TempDir())
	repo := t.TempDir()
	for _, directory := range []string{"generated", "src"} {
		if err := os.Mkdir(filepath.Join(repo, directory), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	policy := "rules:\n  - id: deny-generated\n    kind: deny_write\n    mode: block\n    paths: ['generated/**']\n    message: generated files\n"
	if err := os.WriteFile(filepath.Join(repo, ".reconc.yml"), []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := compiler.CompileRepoPolicy(repo, "test"); err != nil {
		t.Fatal(err)
	}
	return repo
}

func toolPayload(t *testing.T, cwd, event, tool, id string, input map[string]interface{}, extra map[string]interface{}) string {
	t.Helper()
	payload := map[string]interface{}{
		"session_id": "working-directory", "cwd": cwd, "hook_event_name": event, "tool_name": tool,
		"tool_use_id": id, "tool_call_id": id, "tool_input": input,
	}
	for key, value := range extra {
		payload[key] = value
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// The tool resolves a relative path in the directory the host reports, so the
// policy has to judge the file there, not the one of that name at the root.
func TestRelativeToolPathsBelongToTheReportedDirectory(t *testing.T) {
	repo := workingDirectoryRepo(t)
	t.Setenv("HOME", repo)
	patch := func(path string) map[string]interface{} {
		return map[string]interface{}{"command": "*** Begin Patch\n*** Add File: " + path + "\n+x\n*** End Patch"}
	}
	for _, test := range []struct {
		name, route, event, tool, directory string
		input                               map[string]interface{}
		blocked                             bool
	}{
		{"codex patch into the denied directory", "codex-pre-tool-use", "PreToolUse", "apply_patch", "generated", patch("a.txt"), true},
		{"codex patch climbing into the denied directory", "codex-pre-tool-use", "PreToolUse", "apply_patch", "src", patch("../generated/a.txt"), true},
		{"codex patch climbing into an open directory", "codex-pre-tool-use", "PreToolUse", "apply_patch", "generated", patch("../src/a.txt"), false},
		{"codex patch at the root", "codex-pre-tool-use", "PreToolUse", "apply_patch", "", patch("generated/a.txt"), true},
		{"codex patch of a same-named nested directory", "codex-pre-tool-use", "PreToolUse", "apply_patch", "src", patch("generated/a.txt"), false},
		{"kimi write", "kimi-pre-tool-use", "PreToolUse", "Write", "generated", map[string]interface{}{"path": "a.txt"}, true},
		{"kimi command", "kimi-pre-tool-use", "PreToolUse", "Bash", "generated", map[string]interface{}{"command": "echo x > a.txt"}, true},
		{"pi write", "pi-pre-tool-use", "tool_call", "write", "generated", map[string]interface{}{"path": "a.txt"}, true},
		{"omp write", "omp-pre-tool-use", "tool_call", "write", "generated", map[string]interface{}{"path": "a.txt"}, true},
		{"zcode write", "zcode-pre-tool-use", "PreToolUse", "Write", "generated", map[string]interface{}{"file_path": "a.txt"}, true},
		// Pi and Oh My Pi open these spellings as another file than their text says.
		{"pi mention", "pi-pre-tool-use", "tool_call", "write", "", map[string]interface{}{"path": "@generated/a.txt"}, true},
		{"pi absolute mention", "pi-pre-tool-use", "tool_call", "write", "", map[string]interface{}{"path": "@" + repo + "/generated/a.txt"}, true},
		{"pi file URL", "pi-pre-tool-use", "tool_call", "write", "", map[string]interface{}{"path": "file://" + repo + "/generated/a.txt"}, true},
		{"pi mention of an open file", "pi-pre-tool-use", "tool_call", "write", "", map[string]interface{}{"path": "@src/a.txt"}, false},
		{"omp absolute mention", "omp-pre-tool-use", "tool_call", "write", "", map[string]interface{}{"path": "@" + repo + "/generated/a.txt"}, true},
		{"omp colon", "omp-pre-tool-use", "tool_call", "write", "", map[string]interface{}{"path": ":./generated/a.txt"}, true},
		{"omp plain name with an at sign", "omp-pre-tool-use", "tool_call", "write", "generated", map[string]interface{}{"path": "@a.txt"}, true},
		{"omp home", "omp-pre-tool-use", "tool_call", "write", "", map[string]interface{}{"path": "~/generated/a.txt"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := toolPayload(t, filepath.Join(repo, test.directory), test.event, test.tool, "call", test.input, nil)
			stdout, stderr, code := runWithStdin(t, body, "hook", "runtime", test.route, repo)
			if blocked := code == 2 && strings.Contains(stderr, "deny-generated"); blocked != test.blocked || (!test.blocked && code != 0) {
				t.Fatalf("code=%d stdout=%s stderr=%s, want blocked=%t", code, stdout, stderr, test.blocked)
			}
		})
	}
}
