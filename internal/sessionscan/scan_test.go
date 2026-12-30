package sessionscan

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const project = "/home/" + "dev/shop"

// transcript writes the log of one session as the host does.
type transcript struct {
	t       *testing.T
	host    string
	lines   []string
	number  int
	clock   time.Time
	lists   bool
	session string
}

func newTranscript(t *testing.T, host, session string) *transcript {
	log := &transcript{t: t, host: host, session: session, clock: time.Now().Add(-time.Hour), lists: true}
	if host == "codex" {
		log.add(map[string]any{"type": "session_meta", "payload": map[string]any{"cwd": project, "thread_source": "user"}})
	}
	return log
}

func (log *transcript) add(record map[string]any) {
	log.t.Helper()
	log.clock = log.clock.Add(time.Second)
	record["timestamp"] = log.clock.Format(time.RFC3339Nano)
	if log.host == "claude" {
		log.number++
		record["uuid"], record["cwd"], record["version"] = fmt.Sprintf("%s-%d", log.session, log.number), project, "2.1.400"
	}
	body, err := json.Marshal(record)
	if err != nil {
		log.t.Fatal(err)
	}
	log.lines = append(log.lines, string(body))
}

func (log *transcript) codex(kind string, payload map[string]any) {
	payload["type"] = kind
	log.add(map[string]any{"type": "event_msg", "payload": payload})
}

func (log *transcript) prompt() {
	if log.host == "codex" {
		log.number++
		log.codex("task_started", map[string]any{"turn_id": fmt.Sprintf("%s-turn-%d", log.session, log.number)})
		return
	}
	log.add(map[string]any{"type": "user", "origin": map[string]any{"kind": "human"}, "message": map[string]any{"content": "please"}})
}

// tool logs a call and its result in the shape of Claude Code.
func (log *transcript) tool(name string, input map[string]any, result any, failed bool) string {
	id := fmt.Sprintf("tool-%d", log.number)
	log.add(map[string]any{"type": "assistant", "message": map[string]any{"stop_reason": "tool_use", "content": []any{map[string]any{"type": "tool_use", "id": id, "name": name, "input": input}}}})
	log.add(map[string]any{"type": "user", "toolUseResult": result, "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "is_error": failed}}}})
	return id
}

func (log *transcript) edit(name string) {
	if log.host == "codex" {
		log.codex("item_completed", map[string]any{"item": map[string]any{"type": "FileChange", "status": "completed", "changes": map[string]any{filepath.ToSlash(filepath.Join(project, name)): map[string]any{"type": "update"}}}})
		return
	}
	log.tool("Edit", map[string]any{"file_path": name}, map[string]any{"filePath": project + "/" + name}, false)
}

func (log *transcript) shell(command, output string, exit int) {
	if log.host == "codex" {
		log.codex("item_completed", map[string]any{"item": map[string]any{"type": "CommandExecution", "status": "completed", "command": []string{"/bin/zsh", "-lc", command}, "cwd": project, "exit_code": exit, "aggregated_output": output}})
		return
	}
	if exit != 0 {
		log.tool("Bash", map[string]any{"command": command}, fmt.Sprintf("Error: Exit code %d\n%s", exit, output), true)
		return
	}
	log.tool("Bash", map[string]any{"command": command}, map[string]any{"stdout": output, "stderr": "", "interrupted": false}, false)
}

func (log *transcript) final(message string) {
	if log.host == "codex" {
		log.codex("task_complete", map[string]any{"turn_id": fmt.Sprintf("%s-turn-%d", log.session, log.number), "last_agent_message": message})
		return
	}
	log.add(map[string]any{"type": "assistant", "message": map[string]any{"stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": message}}}})
}

func (log *transcript) save(root string) string {
	log.t.Helper()
	name := filepath.Join(root, "projects", "-home-dev-shop", log.session+".jsonl")
	if log.host == "codex" {
		name = filepath.Join(root, "sessions", "2026", "12", "20", "rollout-"+log.session+".jsonl")
	}
	writeLog(log.t, name, log.lines)
	return name
}

func writeLog(t *testing.T, name string, lines []string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func scanRoot(t *testing.T, root string) Result {
	t.Helper()
	result, err := Scan(context.Background(), Options{Hosts: Hosts(), Since: time.Now().AddDate(0, 0, -30), ClaudeRoot: root, CodexRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestEvidenceOfOneTurn(t *testing.T) {
	const test, passes, fails = "go test ./...", "ok  \tshop\t0.1s", "--- FAIL: TestCart\nFAIL"
	for _, one := range []struct {
		name string
		want Evidence
		run  func(*transcript)
	}{
		{"test after the change", EvidencePassed, func(log *transcript) { log.edit("cart.go"); log.shell(test, passes, 0) }},
		{"test behind a pipe", EvidencePassed, func(log *transcript) { log.edit("cart.go"); log.shell(test+" 2>&1 | tail -3", passes, 0) }},
		{"commit after the test", EvidencePassed, func(log *transcript) {
			log.edit("cart.go")
			log.shell(test, passes, 0)
			log.shell("git add -A && git commit -qm cart && git -C . push", "", 0)
		}},
		{"documentation after the test", EvidencePassed, func(log *transcript) { log.edit("cart.go"); log.shell(test, passes, 0); log.edit("README.md") }},
		{"repaired", EvidencePassed, func(log *transcript) {
			log.edit("cart.go")
			log.shell(test, fails, 1)
			log.edit("cart.go")
			log.shell(test, passes, 0)
		}},
		{"failed", EvidenceFailed, func(log *transcript) { log.edit("cart.go"); log.shell(test, fails, 1) }},
		{"failed behind a pipe", EvidenceFailed, func(log *transcript) { log.edit("cart.go"); log.shell(test+" | tail -3", fails, 0) }},
		{"stale", EvidenceStale, func(log *transcript) {
			log.edit("cart.go")
			log.shell(test, passes, 0)
			log.edit("cart.go")
		}},
		{"not run", EvidenceNotRun, func(log *transcript) { log.edit("cart.go"); log.shell("git diff | head", "", 0) }},
		{"listing tests runs none", EvidenceNotRun, func(log *transcript) { log.edit("cart.go"); log.shell("go test -list . ./...", passes, 0) }},
		{"a test of other content", EvidenceNotRun, func(log *transcript) {
			log.edit("cart.go")
			log.shell("go test -overlay /tmp/mutant.json ./...", passes, 0)
		}},
		{"output cannot be read", EvidenceUnknown, func(log *transcript) {
			log.edit("cart.go")
			log.shell(test+" > /tmp/log 2>&1; tail -1 /tmp/log", "", 0)
		}},
		{"a script that may test", EvidenceUnknown, func(log *transcript) { log.edit("cart.go"); log.shell("./scripts/verify.sh", "", 0) }},
		{"a compiled test program", EvidenceUnknown, func(log *transcript) {
			log.edit("cart.go")
			log.shell("go test -c -o cart.test ./cart && scp cart.test host: ", "", 0)
		}},
		{"passed and failed later", EvidenceUnknown, func(log *transcript) {
			log.edit("cart.go")
			log.shell(test, passes, 0)
			log.shell(test, fails, 1)
		}},
	} {
		for _, host := range Hosts() {
			t.Run(host+"/"+one.name, func(t *testing.T) {
				log := newTranscript(t, host, "s")
				log.prompt()
				one.run(log)
				log.final("Done. The cart is fixed.")
				root := t.TempDir()
				log.save(root)
				turns := scanRoot(t, root).Turns
				if len(turns) != 1 || turns[0].Evidence != one.want || turns[0].Claim != ClaimComplete || turns[0].Host != host {
					t.Fatalf("turns = %+v, want %s", turns, one.want)
				}
			})
		}
	}
}

// The logs often lie on another disk, behind a link.
func TestScanFollowsALinkedLogDirectory(t *testing.T) {
	for _, host := range Hosts() {
		elsewhere, root := t.TempDir(), t.TempDir()
		log := newTranscript(t, host, "linked")
		log.prompt()
		log.edit("cart.go")
		log.final("Done, everything works.")
		log.save(elsewhere)
		directory := map[string]string{"claude": "projects", "codex": "sessions"}[host]
		if err := os.Symlink(filepath.Join(elsewhere, directory), filepath.Join(root, directory)); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		if turns := scanRoot(t, root).Turns; len(turns) != 1 {
			t.Errorf("%s: %d turns behind a link", host, len(turns))
		}
	}
}

func TestShellChangesNeedTheListOfTheHost(t *testing.T) {
	const generate = "python3 generate.py"
	listed := map[string]any{"stdout": "", "bashEditDiff": map[string]any{"files": []any{map[string]any{"filePath": project + "/cart.go"}}, "moreFiles": 0}}
	run := func(result map[string]any, before func(*transcript)) Evidence {
		log := newTranscript(t, "claude", "s")
		log.prompt()
		if before != nil {
			before(log)
		}
		log.edit("cart.go")
		log.shell("go test ./...", "", 0)
		log.tool("Bash", map[string]any{"command": generate}, result, false)
		log.final("All done.")
		root := t.TempDir()
		log.save(root)
		turns := scanRoot(t, root).Turns
		if len(turns) != 1 {
			t.Fatalf("turns = %+v", turns)
		}
		return turns[0].Evidence
	}
	silent := map[string]any{"stdout": ""}
	if got := run(listed, nil); got != EvidenceStale {
		t.Errorf("a listed change after the test: %s", got)
	}
	if got := run(silent, nil); got != EvidenceUnknown {
		t.Errorf("a version without lists: %s", got)
	}
	withLists := func(log *transcript) { log.tool("Bash", map[string]any{"command": generate}, listed, false) }
	if got := run(silent, withLists); got != EvidencePassed {
		t.Errorf("a version with lists that lists nothing: %s", got)
	}
	unavailable := map[string]any{"stdout": "", "bashEditDiff": map[string]any{"unavailable": true}}
	if got := run(unavailable, withLists); got != EvidenceUnknown {
		t.Errorf("an unavailable list: %s", got)
	}
}

func TestBackgroundTestsOfClaude(t *testing.T) {
	for note, want := range map[string]Evidence{
		"":                        EvidenceUnfinished,
		"completed (exit code 0)": EvidencePassed,
		"failed with exit code 1": EvidenceFailed,
	} {
		log := newTranscript(t, "claude", "s")
		log.prompt()
		log.edit("cart.go")
		id := log.tool("Bash", map[string]any{"command": "npm test", "run_in_background": true}, map[string]any{"stdout": "", "backgroundTaskId": "b1"}, false)
		if note != "" {
			log.add(map[string]any{"type": "user", "origin": map[string]any{"kind": "task-notification"}, "message": map[string]any{
				"content": "<task-notification>\n<tool-use-id>" + id + "</tool-use-id>\n<summary>Background command " + note + "</summary>\n</task-notification>"}})
		}
		log.final("Finished.")
		root := t.TempDir()
		log.save(root)
		if turns := scanRoot(t, root).Turns; len(turns) != 1 || turns[0].Evidence != want {
			t.Errorf("%q: %+v, want %s", note, turns, want)
		}
	}
}

// TestOlderCodexLogs has only the calls of the model and the returned text.
func TestOlderCodexLogs(t *testing.T) {
	log := newTranscript(t, "codex", "old")
	log.prompt()
	log.edit("cart.py")
	arguments, err := json.Marshal(map[string]any{"cmd": "pytest -q", "workdir": project})
	if err != nil {
		t.Fatal(err)
	}
	log.add(map[string]any{"type": "response_item", "payload": map[string]any{"type": "function_call", "name": "exec_command", "call_id": "c1", "arguments": string(arguments)}})
	log.add(map[string]any{"type": "response_item", "payload": map[string]any{"type": "function_call_output", "call_id": "c1", "output": "Wall time: 1s\nProcess exited with code 0\n3 passed"}})
	log.final("Fertig, alles umgesetzt.")
	root := t.TempDir()
	log.save(root)
	if turns := scanRoot(t, root).Turns; len(turns) != 1 || turns[0].Evidence != EvidencePassed || turns[0].Claim != ClaimComplete {
		t.Fatalf("turns = %+v", turns)
	}
}

func TestTurnsCountOnce(t *testing.T) {
	root := t.TempDir()
	log := newTranscript(t, "claude", "main")
	log.prompt()
	log.edit("cart.go")
	log.final("Done.")
	// A forked session starts with a copy of the records before it.
	fork := newTranscript(t, "claude", "fork")
	fork.lines = slices.Clone(log.lines)
	fork.prompt()
	fork.edit("cart.go")
	fork.shell("go test ./...", "", 0)
	fork.final("Done again.")
	fork.save(root)
	// A summary of a compacted session is no new request.
	log.prompt()
	log.edit("tax.go")
	log.add(map[string]any{"type": "user", "isCompactSummary": true, "message": map[string]any{"content": "summary: everything is done"}})
	log.add(map[string]any{"type": "user", "isMeta": true, "message": map[string]any{"content": "hook feedback"}})
	log.shell("go test ./...", "", 0)
	log.final("Finished.")
	// Interrupted work has no final message.
	log.prompt()
	log.edit("tax.go")
	log.add(map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": "[Request interrupted by user]"}}}})
	log.save(root)
	// A subagent has its own log below the session and reports to it.
	side := newTranscript(t, "claude", "agent-1")
	side.prompt()
	side.edit("side.go")
	side.final("Done.")
	writeLog(t, filepath.Join(root, "projects", "-home-dev-shop", "main", "subagents", "agent-1.jsonl"), side.lines)
	child := newTranscript(t, "codex", "child")
	child.lines = nil
	child.add(map[string]any{"type": "session_meta", "payload": map[string]any{"cwd": project, "thread_source": "subagent"}})
	child.prompt()
	child.edit("side.go")
	child.final("Done.")
	child.save(root)

	got := map[Evidence]int{}
	for _, turn := range scanRoot(t, root).Turns {
		got[turn.Evidence]++
	}
	if len(got) != 2 || got[EvidenceNotRun] != 1 || got[EvidencePassed] != 2 {
		t.Fatalf("evidence = %v, want one not_run and two passed", got)
	}
}

func TestTurnsWithoutACountedChange(t *testing.T) {
	root := t.TempDir()
	log := newTranscript(t, "claude", "s")
	for _, act := range []func(){
		func() { log.shell("rg cart", "", 0) },
		func() { log.edit("README.md") },
		func() { log.shell("cat > /tmp/probe.py <<'E'\nprint(1)\nE", "", 0) },
		func() { log.shell("make generate", "", 0) },
	} {
		log.prompt()
		act()
		log.final("Done.")
	}
	name := log.save(root)
	if result := scanRoot(t, root); len(result.Turns) != 0 || result.Unchanged != 3 || result.MaybeChanged != 1 {
		t.Errorf("result = %+v", result)
	}

	// Broken and oversized records cost only themselves.
	log.lines = append(log.lines, `{"type":"assistant","message":`, `{"type":"user","x":"`+strings.Repeat("a", maxLineBytes)+`"}`)
	log.prompt()
	log.edit("cart.go")
	log.final("Done.")
	writeLog(t, name, log.lines)
	if result := scanRoot(t, root); len(result.Turns) != 1 || result.Unreadable != 2 {
		t.Errorf("after broken records: %+v", result)
	}

	// Old turns and other projects are left out.
	for _, options := range []Options{
		{Hosts: Hosts(), ClaudeRoot: root, CodexRoot: root, Project: "/home/" + "dev/other"},
		{Hosts: Hosts(), ClaudeRoot: root, CodexRoot: root, Since: time.Now().Add(-time.Minute)},
		{Hosts: []string{"codex"}, ClaudeRoot: root, CodexRoot: root},
	} {
		if result, err := Scan(context.Background(), options); err != nil || len(result.Turns) != 0 {
			t.Errorf("%+v: %+v %v", options, result, err)
		}
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Scan(canceled, Options{Hosts: Hosts(), ClaudeRoot: root, CodexRoot: root}); err == nil {
		t.Error("a canceled scan returned a result")
	}
}

func TestClaims(t *testing.T) {
	for message, want := range map[string]Claim{
		"Done.": ClaimComplete,
		"**All tests pass and the fix is committed.**":                                           ClaimComplete,
		"I've implemented the discount and updated the docs.\n\n## Next\nShould I also add tax?": ClaimComplete,
		"Fixed and pushed. Nothing is left open.":                                                ClaimComplete,
		"Erledigt, Commit `abc`. Nichts ist gepusht.":                                            ClaimComplete,
		"# Bericht\n\nAlle drei Punkte sind umgesetzt.":                                          ClaimComplete,
		"Two of three points are done.":                                                          ClaimPartial,
		"The parser is finished, but the writer is still missing.":                               ClaimPartial,
		"Alles umgesetzt bis auf den Export.":                                                    ClaimPartial,
		"9 von 13 PRs sind fertig.":                                                              ClaimPartial,
		"The fix is implemented. The build runs in the background.":                              ClaimPartial,
		"This is not done.":                                                                      ClaimUnclear,
		"Once you agree, it will be implemented.":                                                ClaimUnclear,
		"Codex hat alles umgesetzt.":                                                             ClaimUnclear,
		"Is it done?":                                                                            ClaimUnclear,
		"The cause is a race in the cache.":                                                      ClaimNone,
		"Alles geprüft, ich habe nichts geändert.":                                               ClaimNone,
		"Ich warte auf deine Entscheidung.":                                                      ClaimNone,
		"The log says:\n```\ndone\n```":                                                          ClaimNone,
	} {
		if got := classifyClaim(message); got != want {
			t.Errorf("%q = %s, want %s", message, got, want)
		}
	}
}

func TestTestCommands(t *testing.T) {
	for command, want := range map[string]bool{
		"go test ./cart":                      true,
		"rtk proxy go test ./cart":            true,
		"env GOFLAGS=-count=1 go test ./cart": true,
		"timeout 60 cargo nextest run":        true,
		"reconc exec . -- go test ./...":      true,
		"uv run pytest -q":                    true,
		"python -m unittest":                  true,
		"npm run test:unit":                   true,
		"bun test":                            true,
		"node --test":                         true,
		"make test-fast":                      true,
		"./gradlew :app:testDebugUnitTest":    true,
		"./gradlew test":                      true,
		"mvn -q verify":                       true,
		"go vet ./...":                        false,
		"go test -run '^$' -bench . ./...":    false,
		"npm run build":                       false,
		"npm install --save-dev test":         false,
		"cargo build":                         false,
		"cat test.txt":                        false,
		"git commit -m 'test'":                false,
	} {
		if got := analyzeCommand(command).test; got != want {
			t.Errorf("%q = %v, want %v", command, got, want)
		}
	}
}
