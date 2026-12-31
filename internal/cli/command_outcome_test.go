package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hostCall is one command call as the host reports it.
type hostCall struct {
	command  string
	cwd      string
	input    map[string]any
	response map[string]any
	failed   bool
	// message replaces what the host reports about a failure.
	message string
}

func (lab *contentLab) hostRun(call hostCall) {
	lab.t.Helper()
	lab.call++
	input := map[string]any{"command": call.command}
	for key, value := range call.input {
		input[key] = value
	}
	fields := map[string]any{"tool_name": "Bash", "tool_use_id": fmt.Sprint("bash-", lab.call), "tool_input": input}
	if call.cwd != "" {
		fields["cwd"] = call.cwd
	}
	if stdout, stderr, code := lab.hook("claude-pre-tool-use", "PreToolUse", fields); code != 0 {
		lab.t.Fatalf("pre: %d %s %s", code, stdout, stderr)
	}
	event, name := "claude-post-tool-use", "PostToolUse"
	if call.failed {
		event, name = "claude-post-tool-use-failure", "PostToolUseFailure"
		fields["error"] = "Exit code 1"
		if call.message != "" {
			fields["error"] = call.message
		}
	} else {
		response := map[string]any{"stdout": "", "stderr": "", "interrupted": false}
		for key, value := range call.response {
			response[key] = value
		}
		fields["tool_response"] = response
	}
	if _, stderr, code := lab.hook(event, name, fields); code != 0 {
		lab.t.Fatalf("post: %d %s", code, stderr)
	}
}

func (lab *contentLab) expectAdvice(want string) {
	lab.t.Helper()
	if text, _ := lab.doneText(); !strings.Contains(text, want) {
		lab.t.Errorf("advice lacks %q:\n%s", want, text)
	}
}

// macOS has no timeout. A run whose wrapper is missing never started the tests.
func TestAMissingWrapperIsNoResult(t *testing.T) {
	for _, test := range []struct {
		message string
		counts  bool
	}{
		{"Exit code 127\n(eval):1: command not found: timeout", false},
		{"Exit code 127\nbash: timeout: command not found", false},
		{"Exit code 127\nsh: 1: timeout: not found", false},
		{"Exit code 127\nsh: 1: helper: not found", true},
		{"Exit code 1\nbash: timeout: command not found", true},
		{"Exit code 124", true},
	} {
		lab := newContentLab(t)
		lab.newSession("one")
		lab.edit("src/a.txt", "edited\n")
		lab.hostRun(hostCall{command: "timeout 60 " + contentCheck, failed: true, message: test.message})
		lab.expect(false)
		lab.hostRun(hostCall{command: contentCheck})
		lab.hostRun(hostCall{command: "timeout 60 " + contentCheck, failed: true, message: test.message})
		if text, done := lab.doneText(); done == test.counts {
			t.Errorf("%q after a passing run, done %t:\n%s", test.message, done, text)
		}
	}
}

func TestUnfinishedHostCommandIsNoResult(t *testing.T) {
	for _, test := range []struct {
		name            string
		input, response map[string]any
	}{
		{name: "background start", input: map[string]any{"run_in_background": true}, response: map[string]any{"backgroundTaskId": "task"}},
		{name: "requested background only", input: map[string]any{"run_in_background": true}},
		{name: "moved after the timeout", response: map[string]any{"backgroundTaskId": "task", "timedOutAfterMs": 120000}},
		{name: "backgrounded for a message", response: map[string]any{"backgroundedToDeliverMessage": true}},
		{name: "interrupted", response: map[string]any{"interrupted": true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			lab := newContentLab(t)
			lab.edit("src/a.txt", "edited\n")
			lab.hostRun(hostCall{command: contentCheck, input: test.input, response: test.response})
			lab.expect(false)
			lab.expectAdvice("cannot see how it ended")
			lab.expectAdvice("reconc exec . --shell -- 'sh check.sh'")
			lab.exec()
			lab.expect(true)
			// Another unfinished run leaves the proof for this content alone.
			lab.hostRun(hostCall{command: contentCheck, input: test.input, response: test.response})
			lab.expect(true)
		})
	}
	t.Run("hidden failure", func(t *testing.T) {
		lab := newContentLab(t)
		lab.edit("src/a.txt", "edited\n")
		lab.hostRun(hostCall{command: contentCheck, response: map[string]any{"hiddenRunFailure": true}})
		lab.expect(false)
		lab.expectAdvice("failed")
	})
}

func TestLatestResultForTheContentDecides(t *testing.T) {
	lab := newContentLab(t)
	lab.edit("src/a.txt", "edited\n")
	lab.bash(contentCheck, nil)
	lab.expect(true)
	lab.hostRun(hostCall{command: contentCheck, failed: true})
	lab.expect(false)
	lab.expectAdvice("failed on the current content")
	lab.bash(contentCheck, nil)
	lab.expect(true)

	// A failure on other content says nothing about this one.
	lab.edit("src/a.txt", "worse\n")
	lab.hostRun(hostCall{command: contentCheck, failed: true})
	lab.expect(false)
	lab.edit("src/a.txt", "edited\n")
	lab.expect(true)

	lab.edit("src/a.txt", "fixed\n")
	lab.bash(contentCheck, nil)
	lab.expect(true)
}

// An experiment that fails and is taken back leaves the judged content as it was.
func TestFailuresOnOtherContentStayThere(t *testing.T) {
	lab := newContentLab(t)
	lab.edit("src/a.txt", "edited\n")
	lab.bash(contentCheck, nil)
	lab.expect(true)
	lab.sh("printf 'worse\\n' > src/a.txt")
	// The second run replaces the receipt of the first one.
	lab.hostRun(hostCall{command: contentCheck, failed: true})
	lab.hostRun(hostCall{command: contentCheck, failed: true})
	lab.sh("printf 'edited\\n' > src/a.txt")
	lab.expect(true)
	lab.expect(true)
	lab.hostRun(hostCall{command: contentCheck, failed: true})
	lab.expect(false)
}

func TestFailedExecEndsAnEarlierSuccess(t *testing.T) {
	for name, rules := range map[string]string{"command": "", "assurance": uncacheableStopPolicies()["assurance"]} {
		t.Run(name, func(t *testing.T) {
			lab := newContentLab(t)
			if rules != "" {
				lab = newContentLabWithPolicy(t, rules)
			}
			lab.write(".gitignore", ".reconc/\nverdict\n")
			lab.write("check.sh", "#!/bin/sh\ntest ! -e verdict\n")
			lab.sh("git add -A && git commit -qm script")
			lab.edit("src/a.txt", "edited\n")
			lab.exec()
			lab.expect(true)
			lab.write("verdict", "no")
			if _, _, code := runWithStdin(t, "", "exec", lab.repo, "--shell", "--", contentCheck); code == 0 {
				t.Fatal("the check should fail")
			}
			lab.expect(false)
			if err := os.Remove(filepath.Join(lab.repo, "verdict")); err != nil {
				t.Fatal(err)
			}
			lab.exec()
			lab.expect(true)
		})
	}
}

func TestResultCountsOnlyForItsDirectory(t *testing.T) {
	for _, policyName := range []string{"command", "assurance"} {
		for _, test := range []struct {
			name, command, cwd string
			valid              bool
		}{
			{"root", "sh check.sh", ".", true},
			{"subdirectory", "sh check.sh", "src", false},
			{"unrelated directory", "sh check.sh", "/", false},
			{"back to the root", "cd .. && sh check.sh", "src", true},
			{"absolute root", "cd ROOT && sh check.sh", "src", true},
			{"absolute root from outside", "cd ROOT && sh check.sh", "/", true},
			{"redirect", "sh check.sh 2>&1", ".", true},
			{"proxy", "rtk sh check.sh", ".", true},
			{"masked", "sh check.sh || true", ".", false},
			{"masked by a pipe", "sh check.sh | tee log", ".", false},
			{"background job", "sh check.sh &", ".", false},
			{"quoted text", `echo "sh check.sh"`, ".", false},
			{"negated", "! sh check.sh", ".", false},
		} {
			t.Run(policyName+"/"+test.name, func(t *testing.T) {
				var lab *contentLab
				if policyName == "assurance" {
					lab = newContentLabWithPolicy(t, uncacheableStopPolicies()["assurance"])
				} else {
					lab = newContentLab(t)
				}
				cwd := test.cwd
				if !filepath.IsAbs(cwd) {
					cwd = filepath.Join(lab.repo, cwd)
				}
				lab.edit("src/a.txt", "edited\n")
				lab.hostRun(hostCall{command: strings.ReplaceAll(test.command, "ROOT", lab.repo), cwd: cwd})
				lab.expect(test.valid)
				if test.name == "subdirectory" && policyName == "command" {
					lab.expectAdvice("not in the directory")
				}
			})
		}
	}
}

func TestSubdirectoryRuleAcceptsItsDirectory(t *testing.T) {
	lab := newContentLabWithPolicy(t, `rules:
  - id: checked
    kind: require_command_success
    mode: block
    when_paths: ["src/**"]
    commands: ["cd src && sh ../check.sh"]
    message: run the check
`)
	lab.edit("src/a.txt", "edited\n")
	lab.hostRun(hostCall{command: "sh ../check.sh", cwd: filepath.Join(lab.repo, "src")})
	lab.expect(true)
}

func TestRepeatedResultWithoutContentStillDecides(t *testing.T) {
	lab := newContentLab(t)
	// Without Git no content is observed, so only the order of results counts.
	if err := os.RemoveAll(filepath.Join(lab.repo, ".git")); err != nil {
		t.Fatal(err)
	}
	lab.write("check.sh", "#!/bin/sh\ntest ! -e verdict\n")
	lab.edit("src/a.txt", "edited\n")
	run := func(want int) {
		t.Helper()
		if _, stderr, code := runWithStdin(t, "", "exec", lab.repo, "--shell", "--", contentCheck); code != want {
			t.Fatalf("exec = %d, want %d: %s", code, want, stderr)
		}
	}
	run(0)
	lab.expect(true)
	lab.write("verdict", "no")
	run(1)
	lab.expect(false)
	if err := os.Remove(filepath.Join(lab.repo, "verdict")); err != nil {
		t.Fatal(err)
	}
	run(0)
	lab.expect(true)
}

func TestRecordedDirectoryIsNotACommandTheAgentRan(t *testing.T) {
	rules := `rules:
  - id: no-directory-change
    kind: forbid_command
    mode: block
    command_match: prefix
    commands: ["cd src"]
    message: stay at the root
`
	for _, failed := range []bool{false, true} {
		lab := newContentLabWithPolicy(t, rules)
		lab.hostRun(hostCall{command: "ls", cwd: filepath.Join(lab.repo, "src"), failed: failed})
		lab.expect(true)
	}
	required := newContentLabWithPolicy(t, `rules:
  - id: listed
    kind: require_command
    mode: block
    when_paths: ["src/**"]
    commands: ["ls"]
    message: list the files
`)
	required.edit("src/a.txt", "edited\n")
	required.expect(false)
	required.hostRun(hostCall{command: "ls", cwd: filepath.Join(required.repo, "src"), failed: true})
	required.expect(true)
}

func TestBackgroundExecRecordsItsRealResult(t *testing.T) {
	lab := newContentLab(t)
	lab.edit("src/a.txt", "edited\n")
	lab.hostRun(hostCall{
		command:  "reconc exec . --shell -- 'sh check.sh'",
		input:    map[string]any{"run_in_background": true},
		response: map[string]any{"backgroundTaskId": "task"},
	})
	lab.expect(false)
	lab.exec()
	lab.expect(true)
}
