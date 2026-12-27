package cli

import (
	"strings"
	"testing"
)

func TestFailedTestNamesSurviveStopCache(t *testing.T) {
	for _, host := range []string{"claude", "codex"} {
		t.Run(host, func(t *testing.T) {
			lab := newContentLab(t)
			lab.edit("src/a.txt", "changed")
			fields := map[string]any{"tool_name": "Bash", "tool_use_id": "native", "tool_input": map[string]string{"command": contentCheck}}
			if out, diag, code := lab.hook(host+"-pre-tool-use", "PreToolUse", fields); code != 0 {
				t.Fatalf("%d: %s %s", code, out, diag)
			}
			const output = "--- FAIL: TestTable (0.00s)\n    --- FAIL: TestTable/one (0.00s)\n        shop_test.go:5: private value\nFAIL\nFAIL\texample.test/shop\t0.010s\nFAIL\n"
			route, event := "claude-post-tool-use-failure", "PostToolUseFailure"
			if host == "codex" {
				route, event = "codex-post-tool-use", "PostToolUse"
				fields["tool_response"] = map[string]any{"exit_code": 1, "stdout": output}
			} else {
				fields["error"] = "exit code 1\n" + output
			}
			if out, diag, code := lab.hook(route, event, fields); code != 0 {
				t.Fatalf("%d: %s %s", code, out, diag)
			}
			for _, active := range []bool{false, true} {
				out, diag, code := lab.hook(host+"-stop", "Stop", map[string]any{"stop_hook_active": active})
				if code != 0 || !strings.Contains(out+diag, "example.test/shop::TestTable/one") || strings.Contains(out+diag, "private value") || active && !strings.Contains(out+diag, "not finished") {
					t.Fatalf("%t: %d %s %s", active, code, out, diag)
				}
			}
			lab.prompt("more")
			lab.edit("src/a.txt", "another edit")
			if text := lab.stopText(); strings.Contains(text, "TestTable/one") {
				t.Fatalf("stale failure: %s", text)
			}
		})
	}
}
