package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/hooks"
)

// The status line says who is connected, and only a hook that cannot run is an
// issue. Text and JSON agree.
func TestStatusNamesTheConnectedAgents(t *testing.T) {
	t.Setenv("KIMI_CODE_HOME", t.TempDir())
	repo := makeCheckRepo(t, "rules: []\n")
	t.Setenv("RECONC_CLAUDE_STATE_DIR", t.TempDir())
	status := func(healthy bool, want ...string) {
		t.Helper()
		text, stderr, code := runWithStdin(t, "", "status", repo)
		body, _, _ := runWithStdin(t, "", "status", repo, "--json")
		var decoded struct {
			Healthy bool     `json:"healthy"`
			Issues  []string `json:"issues"`
		}
		if err := json.Unmarshal([]byte(body), &decoded); err != nil {
			t.Fatal(err)
		}
		if code != 0 || strings.HasPrefix(text, "[OK]") != healthy || decoded.Healthy != healthy || (len(decoded.Issues) == 0) != healthy {
			t.Fatalf("status = %d %s%s\n%s", code, text, stderr, body)
		}
		for _, part := range want {
			if !strings.Contains(text, part) {
				t.Fatalf("status does not say %q: %s", part, text)
			}
		}
	}
	install := func(kind string) {
		t.Helper()
		if output, stderr, code := runWithStdin(t, "", "hook", "install", kind, repo); code != 0 {
			t.Fatalf("install %s: %s%s", kind, output, stderr)
		}
	}
	status(true, "no agent connected; run `reconc hook install AGENT`")
	install(hooks.KindClaudeCode)
	status(true, "agents: claude-code, no event seen yet")
	if _, stderr, code := runWithStdin(t, `{"session_id":"one","hook_event_name":"SessionStart","source":"startup"}`, "hook", "runtime", "claude-session-start", repo); code != 0 {
		t.Fatal(stderr)
	}
	status(true, "last event within the last 6 hours from claude-code")
	for _, kind := range []string{hooks.KindOpenCode, hooks.KindCursor, hooks.KindGitHubCopilot} {
		install(kind)
	}
	status(true, "4 agents connected")

	plugin := filepath.Join(repo, ".opencode", "plugins", "reconc.js")
	body, err := os.ReadFile(plugin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plugin, append(body, "// from another version\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	status(true, "4 agents connected", "1 hook(s) of another Reconc version; `reconc hook install --outdated .` renews them")

	if err := os.Remove(filepath.Join(repo, filepath.FromSlash(hooks.WrapperPath))); err != nil {
		t.Fatal(err)
	}
	status(false, "hook does not work: configuration is complete but tools/reconc/bin/hook is missing", "reconc hook install claude-code .")
}

// The first init of an ordinary repository knows no agent. Once one is connected,
// neither a later init nor one in a clone asks for it again.
func TestInitNoticesTheConnectedAgent(t *testing.T) {
	t.Setenv("KIMI_CODE_HOME", t.TempDir())
	t.Setenv("RECONC_HOME", t.TempDir())
	t.Setenv("RECONC_CLAUDE_STATE_DIR", t.TempDir())
	lab := &contentLab{t: t, repo: t.TempDir(), session: "one"}
	lab.sh("git init -q")
	expect := func(want string) {
		t.Helper()
		if output := lab.init(); !strings.Contains(output, want) {
			t.Fatalf("init does not say %q:\n%s", want, output)
		}
	}
	expect("Next: connect your agent")
	if output, stderr, code := runWithStdin(t, "", "hook", "install", hooks.KindClaudeCode, lab.repo); code != 0 {
		t.Fatalf("install: %s%s", output, stderr)
	}
	expect("You are done. Start your agent.")
	if err := os.Remove(filepath.Join(lab.repo, filepath.FromSlash(hooks.WrapperPath))); err != nil {
		t.Fatal(err)
	}
	if output, _, _ := runWithStdin(t, "", "status", lab.repo); !strings.Contains(output, "run `reconc hook install claude-code .`") {
		t.Fatalf("status names no repair: %s", output)
	}
}

func TestEventAge(t *testing.T) {
	now := time.Now()
	for _, test := range []struct{ seen, want string }{
		{now.Add(-time.Minute).UTC().Format(time.RFC3339), "within the last 6 hours"},
		{now.Add(-7 * time.Hour).UTC().Format(time.RFC3339Nano), "7 hours ago"},
		{now.Add(-50 * time.Hour).UTC().Format(time.RFC3339), "2 days ago"},
		{"2999-01-01T00:00:00Z", "2999-01-01T00:00:00Z"},
		{"soon", "soon"},
	} {
		if got := eventAge(test.seen); got != test.want {
			t.Errorf("%s: %s, want %s", test.seen, got, test.want)
		}
	}
}
