package cli

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestEveryCommitCycleKeepsItsProof(t *testing.T) {
	lab := newContentLab(t)
	for turn := 1; turn <= 6; turn++ {
		lab.edit("src/a.txt", fmt.Sprintf("v%d\n", turn))
		lab.bash(contentCheck, nil)
		lab.sh(fmt.Sprintf("git add -A && git commit -qm c%d", turn))
		if stop := lab.stopText(); strings.Contains(stop, `"block"`) {
			t.Fatalf("turn %d: %s", turn, stop)
		}
	}
	lab.expect(true)
}

func TestOnlyAWorkingSessionOwnsAForeignWrite(t *testing.T) {
	for _, test := range []struct {
		name    string
		first   func(*contentLab)
		allowed bool
	}{
		{"no other session", func(*contentLab) {}, false},
		{"verified and left", func(lab *contentLab) {
			lab.edit("src/a.txt", "one\n")
			lab.bash(contentCheck, nil)
			lab.expect(true)
			lab.sh("git add -A && git commit -qm one")
		}, false},
		{"ended without a check", func(lab *contentLab) {
			lab.edit("src/a.txt", "one\n")
			lab.hook("claude-session-end", "SessionEnd", map[string]any{"reason": "exit"})
			lab.sh("git add -A && git commit -qm one")
		}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			lab := newContentLab(t)
			test.first(lab)
			lab.session = "two"
			lab.start()
			lab.bash("printf broken > src/a.txt", nil)
			lab.expect(test.allowed)
		})
	}
}

func TestALaterFailureEndsAStagedSuccess(t *testing.T) {
	for _, viaExec := range []bool{false, true} {
		t.Run(fmt.Sprint("reconc exec ", viaExec), func(t *testing.T) {
			lab := newContentLab(t)
			lab.sh("printf '#!/bin/sh\\ntest ! -e ../fails\\n' > check.sh && git add -A && git commit -qm check")
			lab.edit("src/a.txt", "one\n")
			lab.sh("git add -A")
			if output, errors, code := runWithStdin(t, "", "exec", lab.repo, "--staged", "--shell", "--", contentCheck); code != 0 {
				t.Fatal(output, errors, code)
			}
			lab.expect(true)
			if viaExec {
				lab.sh("touch ../fails")
				if _, _, code := runWithStdin(t, "", "exec", lab.repo, "--shell", "--", contentCheck); code == 0 {
					t.Fatal("the command did not fail")
				}
				lab.sh("rm ../fails")
			} else {
				lab.bashFails(contentCheck, "later")
			}
			lab.expect(false)
		})
	}
}

// bashFails reports a failed command. An empty id is a host without call IDs.
func (lab *contentLab) bashFails(command, id string) {
	lab.t.Helper()
	fields := map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": command}}
	if id != "" {
		fields["tool_use_id"] = id
	}
	lab.hook("claude-pre-tool-use", "PreToolUse", fields)
	fields["error"] = "exit 1"
	lab.hook("claude-post-tool-use-failure", "PostToolUseFailure", fields)
}

// A declined call leaves a start record, so the next result of a host without
// call IDs has no receipt. Its time still orders it.
func TestAFailureWithoutReceiptEndsAnEarlierSuccess(t *testing.T) {
	lab := newContentLab(t)
	lab.edit("src/a.txt", "one\n")
	call := map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": contentCheck}}
	lab.hook("claude-pre-tool-use", "PreToolUse", call)
	lab.hook("claude-post-tool-use", "PostToolUse", map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": contentCheck}, "tool_response": map[string]any{"stdout": ""}})
	lab.expect(true)
	time.Sleep(10 * time.Millisecond)
	lab.hook("claude-pre-tool-use", "PreToolUse", call)
	lab.bashFails(contentCheck, "")
	lab.expect(false)
}

func TestTooManyChangedPathsNameTheRemedy(t *testing.T) {
	lab := newContentLab(t)
	if err := os.Mkdir(lab.repo+"/data", 0o755); err != nil {
		t.Fatal(err)
	}
	for index := range 4200 {
		if err := os.WriteFile(fmt.Sprintf("%s/data/%d", lab.repo, index), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lab.sh("printf shell > src/a.txt")
	lab.exec()
	text, passed := lab.doneText()
	if passed || !strings.Contains(text, ".gitignore") || !strings.Contains(text, "4201 changed paths") {
		t.Fatalf("done passed %t:\n%s", passed, text)
	}
	lab.sh("echo data/ > .gitignore")
	lab.exec()
	lab.expect(true)
}

func TestAReceiptThatIsTooLargeKeepsTheResult(t *testing.T) {
	lab := newContentLab(t)
	directory := lab.repo + "/big/" + strings.Repeat("d", 200) + "/" + strings.Repeat("e", 200)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	for index := range 4000 {
		if err := os.WriteFile(fmt.Sprintf("%s/%d-%s", directory, index, strings.Repeat("g", 100)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lab.edit("src/a.txt", "one\n")
	if output, errors, code := runWithStdin(t, "", "exec", lab.repo, "--shell", "--", contentCheck); code != 0 {
		t.Fatalf("exec: %d %s %s", code, output, errors)
	}
}

func TestACommandThatWritesItsInputsGetsAdvice(t *testing.T) {
	lab := newContentLab(t)
	lab.sh("printf '#!/bin/sh\\necho $$ > src/out.txt\\n' > check.sh && git add -A && git commit -qm check")
	lab.edit("src/a.txt", "one\n")
	lab.exec()
	if text, passed := lab.doneText(); passed || !strings.Contains(text, "another run cannot help") {
		t.Fatalf("done passed %t:\n%s", passed, text)
	}
}

func TestStagingInsideASubmoduleKeepsTheProof(t *testing.T) {
	lab := newContentLab(t)
	module := t.TempDir()
	lab.sh("cd '" + module + "' && git init -q && git config user.name t && git config user.email t@example.com && echo x > f && git add -A && git commit -qm s")
	lab.sh("git -c protocol.file.allow=always submodule add -q '" + module + "' src/sub && git commit -qm sub")
	lab.sh("echo y > src/sub/f && echo z > src/sub/new")
	lab.exec()
	lab.expect(true)
	lab.sh("cd src/sub && git add -A")
	lab.expect(true)
	lab.sh("echo other > src/sub/f")
	lab.expect(false)
}
