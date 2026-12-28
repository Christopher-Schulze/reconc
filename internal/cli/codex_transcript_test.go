package cli

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/runtime/agentsession"
)

// Reduced from a local Codex 0.180.0 run. Keep the file URI and envelope.
func codexRecord(repo, id, command string) string {
	path := filepath.ToSlash(repo)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	cwd := (&url.URL{Scheme: "file", Path: path}).String()
	return fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","thread_id":"s","turn_id":"turn","item":{"type":"CommandExecution","id":%q,"command":["bash","-lc",%q],"cwd":%q,"status":"completed","exit_code":0},"started_at_ms":1798408585207,"completed_at_ms":1798408585803}}`+"\n", id, command, cwd)
}

func codexLog(t *testing.T, data string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	dir := filepath.Join(home, "sessions")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout.jsonl")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCodexNativeResult(t *testing.T) {
	repo := bootstrapE2ERepo(t)
	pass := codexRecord(repo, "run", "go test ./...")
	fail := strings.NewReplacer(`"completed"`, `"failed"`, `"exit_code":0`, `"exit_code":1`).Replace(pass)
	other := strings.Replace(fail, `"run"`, `"another"`, 1)
	for i, tc := range []struct{ name, data, want string }{
		{"passed", pass, "success"}, {"failed", fail, "failure"}, {"concurrent", other + pass, "success"},
		{"duplicate", pass + pass, ""}, {"conflict", pass + fail, ""}, {"empty", "", ""}, {"other", other, ""},
		{"command", strings.Replace(pass, "go test", "go vet", 1), ""},
		{"extra newline", codexRecord(repo, "run", "go test ./...\n"), ""},
		{"different turn", strings.Replace(pass, `"turn"`, `"earlier"`, 1), ""},
		{"directory", codexRecord(repo+"2", "run", "go test ./..."), ""},
		{"string", strings.Replace(pass, `"exit_code":0`, `"exit_code":"0"`, 1), ""},
		{"status", strings.Replace(pass, `"completed"`, `"failed"`, 1), ""},
		{"clock", strings.Replace(pass, "1798408585803", "1", 1), ""},
		{"before tail", pass + strings.Repeat(" ", 4<<20) + "\n", ""},
		{"at end", strings.Repeat(" ", 4<<20) + "\n" + pass, "success"},
		{"link", pass, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := codexLog(t, tc.data)
			if tc.name == "link" {
				link := filepath.Join(filepath.Dir(path), "outside")
				outside := filepath.Join(t.TempDir(), "rollout")
				if err := os.WriteFile(outside, []byte(pass), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, link); err != nil {
					t.Fatal(err)
				}
				path = link
			}
			session := fmt.Sprintf("case%d", i)
			body := fmt.Sprintf(`{"session_id":%q,"turn_id":"turn","cwd":%q,"transcript_path":%q,"tool_name":"Bash","tool_input":{"command":"go test ./..."},"tool_use_id":"run","tool_response":"ok"}`, session, repo, path)
			_, diag, code := runWithStdin(t, body, "hook", "runtime", "codex-post-tool-use", repo)
			state, err := agentsession.LoadSessionState(repo, session)
			if err != nil || code != 0 {
				t.Fatalf("%v %d %s", err, code, diag)
			}
			if tc.want == "" {
				if len(state.CommandResults) != 0 || !strings.Contains(diag, "reconc exec") {
					t.Fatalf("unexpected evidence %v %s", state.CommandResults, diag)
				}
			} else if len(state.CommandResults) != 1 || state.CommandResults[0].Outcome != tc.want {
				t.Fatalf("results %v %s", state.CommandResults, diag)
			}
		})
	}
}

func codexOutcome(t *testing.T, repo, session, path string) string {
	t.Helper()
	body := fmt.Sprintf(`{"session_id":%q,"turn_id":"turn","cwd":%q,"transcript_path":%q,"tool_name":"Bash","tool_input":{"command":"go test ./..."},"tool_use_id":"run","tool_response":"ok"}`, session, repo, path)
	_, diag, _ := runWithStdin(t, body, "hook", "runtime", "codex-post-tool-use", repo)
	state, err := agentsession.LoadSessionState(repo, session)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.CommandResults) != 1 {
		return diag
	}
	return string(state.CommandResults[0].Outcome)
}

func TestCodexRecordArrivesInLongLog(t *testing.T) {
	repo := bootstrapE2ERepo(t)
	path := codexLog(t, strings.Repeat(" ", 5<<20)+"\n")
	written := make(chan error, 1)
	go func() {
		time.Sleep(40 * time.Millisecond)
		log, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err == nil {
			_, err = log.WriteString(codexRecord(repo, "run", "go test ./..."))
			err = errors.Join(err, log.Close())
		}
		written <- err
	}()
	got := codexOutcome(t, repo, "long", path)
	if err := <-written; err != nil || got != "success" {
		t.Fatalf("%v %s", err, got)
	}
}

func TestCodexHomeBehindLink(t *testing.T) {
	repo := bootstrapE2ERepo(t)
	path := codexLog(t, codexRecord(repo, "run", "go test ./..."))
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "codex")
	if err := os.Symlink(filepath.Dir(filepath.Dir(real)), link); err != nil {
		t.Skip(err)
	}
	t.Setenv("CODEX_HOME", link)
	for i, name := range []string{real, filepath.Join(link, "sessions", "rollout.jsonl")} {
		if got := codexOutcome(t, repo, fmt.Sprint("link", i), name); got != "success" {
			t.Errorf("%s: %s", name, got)
		}
	}
}
