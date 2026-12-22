package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const scanMarker = "zq9marker"

// writeScanLogs fills every text field of both logs with the marker.
func writeScanLogs(t *testing.T, claude, codex string) {
	t.Helper()
	stamp := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	root := "/home/" + scanMarker + "/shop"
	record := func(uuid, kind, rest string) string {
		return fmt.Sprintf(`{"type":%q,"uuid":"%s-%s","sessionId":%q,"gitBranch":%q,"timestamp":%q,"cwd":%q,"version":"2.1.400",%s}`, kind, scanMarker, uuid, scanMarker, scanMarker, stamp, root, rest)
	}
	write := func(name string, lines ...string) {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(claude, "projects", "-"+scanMarker, scanMarker+".jsonl"),
		record("1", "user", `"origin":{"kind":"human"},"message":{"content":"`+scanMarker+` prompt"}`),
		record("2", "assistant", `"message":{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"a","name":"Edit","input":{"file_path":"`+scanMarker+`"}}]}`),
		record("3", "user", `"toolUseResult":{"filePath":"`+root+"/"+scanMarker+`.go"},"message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"`+scanMarker+`"}]}`),
		record("4", "assistant", `"message":{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"b","name":"Bash","input":{"command":"echo `+scanMarker+`"}}]}`),
		record("5", "user", `"toolUseResult":{"stdout":"`+scanMarker+`"},"message":{"content":[{"type":"tool_result","tool_use_id":"b"}]}`),
		record("6", "assistant", `"message":{"stop_reason":"end_turn","content":[{"type":"text","text":"Done with `+scanMarker+`."}]}`),
		`{"type":"assistant","`+scanMarker)
	event := func(payload string) string {
		return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":%s}`, stamp, payload)
	}
	write(filepath.Join(codex, "sessions", "2026", "12", "20", "rollout-"+scanMarker+".jsonl"),
		fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"id":%q,"cwd":%q,"thread_source":"user"}}`, stamp, scanMarker, root),
		event(`{"type":"task_started","turn_id":"`+scanMarker+`"}`),
		event(`{"type":"item_completed","item":{"type":"FileChange","status":"completed","changes":{"`+root+`/a.py":{"type":"update"}}}}`),
		event(`{"type":"item_completed","item":{"type":"CommandExecution","command":["/bin/sh","-c","pytest `+scanMarker+`"],"cwd":"`+root+`","exit_code":0,"aggregated_output":"`+scanMarker+`"}}`),
		event(`{"type":"task_complete","turn_id":"`+scanMarker+`","last_agent_message":"Finished `+scanMarker+`."}`))
}

func TestScanShowsOnlyCounts(t *testing.T) {
	claude, codex := t.TempDir(), t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	t.Setenv("CODEX_HOME", codex)
	writeScanLogs(t, claude, codex)
	for _, args := range [][]string{{"scan"}, {"scan", "--json"}, {"scan", "--markdown"}, {"scan", "--host", "codex"}} {
		text, code := runText(args...)
		if code != 0 {
			t.Fatalf("%v: %d %s", args, code, text)
		}
		if strings.Contains(text, scanMarker) || strings.Contains(text, claude) || strings.Contains(text, codex) {
			t.Errorf("%v prints content of a log:\n%s", args, text)
		}
		if lines := strings.Split(strings.TrimSpace(text), "\n"); args[len(args)-1] != "--json" {
			if len(lines) > 20 {
				t.Errorf("%v prints %d lines", args, len(lines))
			}
			for _, line := range lines {
				if len(line) > 80 {
					t.Errorf("%v: line of %d columns: %s", args, len(line), line)
				}
			}
		}
	}
	text, _ := runText("scan")
	if !strings.HasPrefix(text, "In 1 of 2 completed tasks, no passing test covered the final code.\n") || !strings.Contains(text, "Unreadable log records: 1.") {
		t.Errorf("scan:\n%s", text)
	}
	report := struct {
		Unproven  int
		Completed struct{ Total, Passed, NotRun int }
	}{}
	body, _ := runText("scan", "--json")
	if err := json.Unmarshal([]byte(body), &report); err != nil || report.Unproven != 1 || report.Completed.Total != 2 || report.Completed.Passed != 1 {
		t.Errorf("report = %+v %v", report, err)
	}
	if examples, code := runText("scan", "--examples", "3"); code != 0 || !strings.Contains(examples, scanMarker+".jsonl:6") || strings.Contains(examples, "prompt") {
		t.Errorf("examples: %d\n%s", code, examples)
	}
}

func TestScanWithoutLogsAndWithWrongFlags(t *testing.T) {
	empty := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(empty, "c"))
	t.Setenv("CODEX_HOME", filepath.Join(empty, "x"))
	if text, code := runText("scan", "--days", "7"); code != 0 || strings.Count(text, "\n") != 1 || !strings.Contains(text, filepath.Join("x", "sessions")) {
		t.Errorf("no logs: %d %s", code, text)
	}
	for _, test := range []struct{ args, want string }{
		{"--examples 3 --markdown", "only in the terminal"},
		{"--examples 3 --json", "only in the terminal"},
		{"--json --markdown", "exclude each other"},
		{"--host cursor", "claude and codex"},
		{"--days 0", "from 1 to 3650"},
		{"--days", "requires a value"},
		{"--nope", "unknown flag"},
		{".", "--project PATH"},
	} {
		if text, code := runText(append([]string{"scan"}, strings.Fields(test.args)...)...); code != 1 || !strings.Contains(text, test.want) {
			t.Errorf("%s: %d %s", test.args, code, text)
		}
	}
}
