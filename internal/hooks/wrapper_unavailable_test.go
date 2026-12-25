//go:build !windows

package hooks

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func setTestHome(t *testing.T, directory string) {
	t.Helper()
	t.Setenv("HOME", directory)
}

// Without any binary each route follows its declared error policy, on an empty
// PATH, where only shell builtins work.
func TestEveryWrapperRouteFollowsItsPolicyWithoutABinary(t *testing.T) {
	repo := t.TempDir()
	wrapper := filepath.Join(repo, filepath.FromSlash(WrapperPath))
	writeExecutableTestFile(t, wrapper, GenerateWrapper().Content)
	run := func(t *testing.T, event, payload string) (string, string, int) {
		t.Helper()
		command := exec.Command("/bin/sh", wrapper, event, repo)
		command.Dir = repo
		command.Env = []string{"PATH=", "HOME=" + repo}
		command.Stdin = strings.NewReader(payload)
		var stdout, stderr strings.Builder
		command.Stdout, command.Stderr = &stdout, &stderr
		if err := command.Run(); err != nil && command.ProcessState == nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(stdout.String()), stderr.String(), command.ProcessState.ExitCode()
	}
	for _, event := range RuntimeEvents() {
		route, ok := RuntimeEvent(event)
		if !ok {
			t.Fatalf("registry lost %s", event)
		}
		t.Run(event, func(t *testing.T) {
			payload := `{"stop_hook_active":false}`
			if route.PlatformKind == KindCursor {
				payload = `{"loop_count":0}`
			} else if route.PlatformKind == KindGrok {
				payload = `{"stopHookActive":false}`
			}
			stdout, stderr, code := run(t, event, payload)
			if !strings.Contains(stderr, "no executable Reconc binary found. Install it: curl ") {
				t.Fatalf("no installation command: %q", stderr)
			}
			if route.ErrorPolicy != FailureBlock {
				if code != 0 || strings.Contains(stdout, "deny") || strings.Contains(stdout, "block") {
					t.Fatalf("an allow route stopped the host: code=%d stdout=%q", code, stdout)
				}
				return
			}
			want := FailureDecision(route, "REASON")
			if want == nil {
				if code != 2 || stdout != "" {
					t.Fatalf("a guarding route did not block: code=%d stdout=%q", code, stdout)
				}
			} else {
				var got map[string]any
				if err := json.Unmarshal([]byte(stdout), &got); err != nil || code != 0 {
					t.Fatalf("decision: code=%d %v %q", code, err, stdout)
				}
				wantJSON, err := json.Marshal(want)
				if err != nil {
					t.Fatal(err)
				}
				gotJSON, err := json.Marshal(got)
				if err != nil {
					t.Fatal(err)
				}
				reason := strings.TrimSpace(strings.Split(stderr, "\n")[0])
				if string(gotJSON) != strings.ReplaceAll(string(wantJSON), "REASON", reason) {
					t.Fatalf("decision = %s, want %s with the reason %q", gotJSON, wantJSON, reason)
				}
			}
			if !isStopEvent(route.Event) {
				return
			}
			for _, later := range []string{`{"stop_hook_active":true}`, `{"stopHookActive": true}`, `{"loop_count":1}`, `{}`, ""} {
				if stdout, stderr, code := run(t, event, later); code != 0 || stdout != "" || !strings.Contains(stderr, "ends unchecked") {
					t.Fatalf("a repeated Stop %q was not released: code=%d stdout=%q stderr=%q", later, code, stdout, stderr)
				}
			}
		})
	}
	for _, event := range []string{"claude-user-prompt-submit", "codex-user-prompt-submit"} {
		var message map[string]string
		if stdout, _, _ := run(t, event, `{}`); json.Unmarshal([]byte(stdout), &message) != nil || !strings.Contains(message["systemMessage"], "Install it: curl ") {
			t.Fatalf("%s does not tell the person: %q", event, stdout)
		}
	}
}

// A desktop application starts hooks without the PATH of a login shell.
func TestWrapperFindsTheDefaultInstallationOutsidePATH(t *testing.T) {
	repo, home, empty := t.TempDir(), t.TempDir(), t.TempDir()
	wrapper := filepath.Join(repo, filepath.FromSlash(WrapperPath))
	writeExecutableTestFile(t, wrapper, GenerateWrapper().Content)
	installed := filepath.Join(home, ".local", "bin", "reconc")
	writeExecutableTestFile(t, installed, "#!/bin/sh\nprintf 'home|%s' \"$*\"\n")
	for _, path := range []string{"", empty} {
		command := exec.Command("/bin/sh", wrapper, "claude-pre-tool-use", repo)
		command.Env = []string{"PATH=" + path, "HOME=" + home}
		output, err := command.CombinedOutput()
		if err != nil || !strings.HasPrefix(string(output), "home|hook runtime claude-pre-tool-use") {
			t.Fatalf("PATH=%q: %v %s", path, err, output)
		}
	}
	setTestHome(t, home)
	t.Setenv("PATH", empty)
	if path, source, err := resolveWrapperBinary(repo); err != nil || path != installed || source != "default-installation" {
		t.Fatalf("status resolves %q from %q: %v", path, source, err)
	}
	// A link there works as on PATH.
	if err := os.Rename(installed, installed+"-real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(installed+"-real", installed); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("/bin/sh", wrapper, "claude-pre-tool-use", repo)
	command.Env = []string{"PATH=", "HOME=" + home}
	if output, err := command.CombinedOutput(); err != nil || !strings.HasPrefix(string(output), "home|") {
		t.Fatalf("a linked installation did not run: %v %s", err, output)
	}
	if path, source, err := resolveWrapperBinary(repo); err != nil || path != installed || source != "default-installation" {
		t.Fatalf("status resolves the link %q from %q: %v", path, source, err)
	}
}

func TestShellQuotedKeepsEveryCharacter(t *testing.T) {
	const text = `{"a":"it's $HOME ` + "`id`" + ` \"x\" \\"}`
	output, err := exec.Command("/bin/sh", "-c", "printf %s "+shellQuoted(text)).Output()
	if err != nil || string(output) != text {
		t.Fatalf("shell reads %q, %v", output, err)
	}
}
