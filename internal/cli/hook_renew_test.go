package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/hooks"
)

// After an update one command brings every connected hook to the present
// version and touches nothing else.
func TestHookInstallOutdatedRenewsWhatIsConnected(t *testing.T) {
	repo := makeCheckRepo(t, "rules: []\n")
	t.Setenv("KIMI_CODE_HOME", t.TempDir())
	run := func(args ...string) (string, string, int) {
		t.Helper()
		return runWithStdin(t, "", append([]string{"hook", "install"}, args...)...)
	}
	for _, kind := range []string{hooks.KindClaudeCode, hooks.KindOpenCode, hooks.KindCursor} {
		if output, stderr, code := run(kind, repo); code != 0 {
			t.Fatalf("%s: %s%s", kind, output, stderr)
		}
	}
	if output, _, code := run("--outdated", repo); code != 0 || !strings.Contains(output, "Every connected hook is current.") {
		t.Fatalf("current hooks: %d %s", code, output)
	}

	read := func(path string) string {
		t.Helper()
		body, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	write := func(path, body string) {
		t.Helper()
		full := filepath.Join(repo, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	claude, opencode, cursor := read(".claude/settings.json"), read(".opencode/plugins/reconc.js"), read(".cursor/hooks.json")
	var settings map[string]any
	if err := json.Unmarshal([]byte(claude), &settings); err != nil {
		t.Fatal(err)
	}
	delete(settings["hooks"].(map[string]any), "PreToolUse")
	settings["model"] = "mine"
	older, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	write(".claude/settings.json", string(older)+"\n")
	write(".opencode/plugins/reconc.js", opencode+"\n// from another version\n")
	// A file that nobody connected and one that is not Reconc's stay.
	write(".pi/extensions/reconc.ts", "export default function mine() {}\n")

	output, stderr, code := run("--outdated", repo)
	if code != 0 || !strings.Contains(output, "claude-code: renewed .claude/settings.json\n") ||
		!strings.Contains(output, "opencode: renewed .opencode/plugins/reconc.js\n") || strings.Contains(output, "cursor") || strings.Contains(output, "pi:") {
		t.Fatalf("renewal: %d\n%s%s", code, output, stderr)
	}
	if renewed := read(".claude/settings.json"); !strings.Contains(renewed, `"PreToolUse"`) || !strings.Contains(renewed, `"model": "mine"`) {
		t.Fatalf("Claude settings: %s", renewed)
	}
	if read(".opencode/plugins/reconc.js") != opencode || read(".cursor/hooks.json") != cursor {
		t.Fatal("a plugin is not the present one or a current hook changed")
	}
	if foreign := read(".pi/extensions/reconc.ts"); foreign != "export default function mine() {}\n" {
		t.Fatalf("a foreign file was replaced: %s", foreign)
	}
	if output, _, code := run("--outdated", repo, "--json"); code != 0 || strings.TrimSpace(output) != "{\n  \"hooks\": []\n}" {
		t.Fatalf("second renewal: %d %s", code, output)
	}
}

func TestHookInstallOutdatedRejectsOtherOperands(t *testing.T) {
	for _, args := range [][]string{{"--outdated", "--force"}, {"--outdated", "a", "b"}, {"claude-code", ".", "--outdated"}} {
		if _, _, code := runWithStdin(t, "", append([]string{"hook", "install"}, args...)...); code != 1 {
			t.Errorf("%v exits %d, want 1", args, code)
		}
	}
}
