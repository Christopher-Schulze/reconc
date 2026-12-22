package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/runtime/agentsession"
)

const verdictPolicy = `rules:
  - id: checked
    kind: require_command_success
    mode: block
    when_paths: ["src/**"]
    commands: ["sh check.sh"]
    message: run the check
  - id: protected
    kind: deny_write
    mode: block
    paths: ["locked/**"]
    message: this file is generated
`

const claimPolicy = `  - id: reviewed
    kind: require_claim
    mode: block
    when_paths: ["src/**"]
    claims: ["reviewed"]
    message: review the change
`

// nextStep is the advice `reconc next --json` gives in either of its shapes.
type nextStep struct {
	State      string `json:"state"`
	Check      string `json:"check"`
	NextAction string `json:"next_action"`
	RuleID     string `json:"rule_id"`
	Actions    []struct {
		Argv                  []string `json:"argv"`
		AuthorizationRequired bool     `json:"authorization_required"`
	} `json:"actions"`
}

var advisedCommand = regexp.MustCompile("`(reconc [^`]+)`")

// command returns the first command the advice names.
func (step nextStep) command() []string {
	for _, action := range step.Actions {
		if len(action.Argv) > 0 {
			return action.Argv
		}
	}
	if match := advisedCommand.FindStringSubmatch(step.NextAction); match != nil {
		return strings.Fields(match[1])
	}
	return nil
}

func (lab *contentLab) next() (nextStep, string, bool) {
	lab.t.Helper()
	stdout, stderr, code := runWithStdin(lab.t, "", "next", lab.repo, "--json")
	if code != 0 && code != 2 {
		lab.t.Fatalf("next = %d: %s%s", code, stdout, stderr)
	}
	var step nextStep
	if err := json.Unmarshal([]byte(stdout), &step); err != nil {
		lab.t.Fatalf("next: %v\n%s", err, stdout)
	}
	return step, stdout, code == 0
}

// verdicts asks all four questions about one state and checks that no answer
// contradicts another.
func (lab *contentLab) verdicts() bool {
	lab.t.Helper()
	_, _, checkCode := runWithStdin(lab.t, "", "check", lab.repo)
	_, nextText, nextClear := lab.next()
	doneText, done := lab.doneText()
	stopText := ""
	if lab.session != "" {
		stopText = lab.stopText()
	}
	stop := strings.Contains(stopText, `"block"`)
	if done && stop {
		lab.t.Errorf("done passes but Stop blocks")
	}
	if stop && checkCode == 0 {
		lab.t.Errorf("Stop blocks but check = %d", checkCode)
	}
	if done && checkCode != 0 {
		lab.t.Errorf("done passes but check = %d", checkCode)
	}
	if checkCode == 0 && !done && strings.Contains(doneText, "policy/current") {
		lab.t.Errorf("check passes but done reports a policy violation:\n%s", doneText)
	}
	for _, rule := range []string{"checked", "protected", "reviewed"} {
		if checkCode == 2 && strings.Contains(stopText, rule) && !strings.Contains(doneText, rule) {
			lab.t.Errorf("Stop names %s but done does not:\n%s", rule, doneText)
		}
	}
	if nextClear != done {
		lab.t.Errorf("next clear=%t, done=%t:\n%s\n%s", nextClear, done, nextText, doneText)
	}
	return done
}

func TestAdviceConverges(t *testing.T) {
	base := func(t *testing.T) *contentLab { return newContentLabWithPolicy(t, verdictPolicy) }
	edited := func(t *testing.T) *contentLab {
		lab := base(t)
		lab.edit("src/a.txt", "edited\n")
		return lab
	}
	for _, test := range []struct {
		name  string
		setup func(t *testing.T) *contentLab
		// human names the rule whose resolution is a human decision.
		human string
		clear bool
	}{
		{name: "nothing changed", setup: base, clear: true},
		{name: "untested edit", setup: edited},
		{name: "stale test", setup: func(t *testing.T) *contentLab {
			lab := edited(t)
			lab.bash(contentCheck, nil)
			lab.edit("src/a.txt", "newer\n")
			return lab
		}},
		{name: "failed test", setup: func(t *testing.T) *contentLab {
			lab := edited(t)
			lab.hostRun(hostCall{command: contentCheck, failed: true})
			return lab
		}},
		{name: "edit of an earlier session", setup: func(t *testing.T) *contentLab {
			lab := edited(t)
			lab.end("other")
			lab.startAs("two", "startup")
			return lab
		}},
		{name: "what-if question before", clear: true, setup: func(t *testing.T) *contentLab {
			lab := base(t)
			if _, _, code := runWithStdin(t, "", "check", lab.repo, "--write", "src/a.txt"); code != 2 {
				t.Fatalf("the what-if question should block, got %d", code)
			}
			return lab
		}},
		{name: "protected file through the shell", human: "protected", setup: func(t *testing.T) *contentLab {
			lab := base(t)
			lab.write("locked/out.txt", "changed\n")
			return lab
		}},
		{name: "source file through the shell", setup: func(t *testing.T) *contentLab {
			lab := base(t)
			lab.write("src/a.txt", "generated\n")
			return lab
		}},
		{name: "missing claim", setup: func(t *testing.T) *contentLab {
			lab := newContentLabWithPolicy(t, verdictPolicy+claimPolicy)
			lab.edit("src/a.txt", "edited\n")
			return lab
		}},
		{name: "stale lockfile", setup: func(t *testing.T) *contentLab {
			lab := edited(t)
			lab.write("policies/rules.yml", strings.Replace(verdictPolicy, "run the check", "run the check now", 1))
			return lab
		}},
		{name: "staged and unstaged mix", setup: func(t *testing.T) *contentLab {
			lab := edited(t)
			lab.sh("git add src/a.txt && printf more >> src/a.txt && printf b2 > src/b.txt")
			return lab
		}},
		{name: "no session", setup: func(t *testing.T) *contentLab {
			lab := base(t)
			lab.end("other")
			lab.session = ""
			lab.write("src/a.txt", "manual\n")
			return lab
		}},
		{name: "uncacheable policy", setup: func(t *testing.T) *contentLab {
			lab := newContentLabWithPolicy(t, uncacheableStopPolicies()["assurance"])
			lab.edit("src/a.txt", "edited\n")
			return lab
		}},
		{name: "open TASK", human: "task/", setup: func(t *testing.T) *contentLab {
			lab := base(t)
			lab.write(".reconc.yml", "task_lifecycle:\n  profile: sections-v1\n")
			lab.write("docs/tasks.md", "# TASK Control Plane\n\n## Active\n\n- [~] 001 Work -> tasks/001-work.md\n\n## Queue\n\n## Blocked\n\n## Done\n")
			lab.write("docs/tasks/001-work.md", "# TASK 001: Work\n\n## Why\n\nx\n\n## Acceptance\n\n- x\n\n## Sub-Tasks\n\n- [~] x\n\n## Notes\n\nx\n\n## Deviations\n\nNone.\n")
			lab.sh("git add -A && git commit -qm task")
			if stdout, stderr, code := runWithStdin(t, "", "refresh", lab.repo); code != 0 {
				t.Fatalf("refresh = %d: %s%s", code, stdout, stderr)
			}
			return lab
		}},
		{name: "commit without a test", setup: func(t *testing.T) *contentLab {
			lab := edited(t)
			lab.sh("git add -A && git commit -qm untested")
			return lab
		}},
		{name: "test, commit", clear: true, setup: func(t *testing.T) *contentLab {
			lab := edited(t)
			lab.bash(contentCheck, nil)
			lab.sh("git add -A && git commit -qm tested")
			return lab
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			lab := test.setup(t)
			t.Chdir(lab.repo)
			seen := []string{}
			for step := 0; ; step++ {
				if lab.verdicts() {
					if test.clear != (step == 0) {
						t.Errorf("done passed after %d steps", step)
					}
					return
				}
				advice, text, _ := lab.next()
				if test.human != "" && strings.HasPrefix(advice.RuleID+advice.Check, test.human) {
					return
				}
				if step == 6 || slices.Contains(seen, text) {
					t.Fatalf("advice does not converge, step %d:\n%s", step, text)
				}
				seen = append(seen, text)
				command := advice.command()
				if len(command) < 2 || command[0] != "reconc" {
					t.Fatalf("advice names no command:\n%s", text)
				}
				if stdout, stderr, code := runWithStdin(t, "", command[1:]...); code != 0 {
					t.Fatalf("%v = %d: %s%s", command, code, stdout, stderr)
				}
			}
		})
	}
}

func TestDirtBeforeTheSessionStaysWithDone(t *testing.T) {
	lab := newContentLabWithPolicy(t, verdictPolicy)
	lab.write("src/a.txt", "dirty before\n")
	lab.startAs("two", "startup")
	if stop := lab.stopText(); strings.Contains(stop, `"block"`) {
		t.Errorf("Stop blocks for dirt the session did not touch:\n%s", stop)
	}
	if text, done := lab.doneText(); done || !strings.Contains(text, "checked") {
		t.Errorf("done must report the untested candidate:\n%s", text)
	}
	lab.write("src/a.txt", "changed in the session\n")
	if stop := lab.stopText(); !strings.Contains(stop, `"block"`) {
		t.Errorf("Stop ignored a change made through the shell:\n%s", stop)
	}
}

func TestConcurrentSessionsAnswerForTheirOwnWrites(t *testing.T) {
	lab := newContentLabWithPolicy(t, verdictPolicy)
	lab.startAs("two", "startup")
	lab.edit("src/b.txt", "second\n")
	lab.session = "one"
	if stop := lab.stopText(); strings.Contains(stop, `"block"`) {
		t.Errorf("a foreign write blocks this session:\n%s", stop)
	}
	lab.session = "two"
	if stop := lab.stopText(); !strings.Contains(stop, `"block"`) {
		t.Errorf("the writing session must answer:\n%s", stop)
	}
}

func TestVerifiedShellChangeIsNotAskedAgain(t *testing.T) {
	lab := newContentLabWithPolicy(t, verdictPolicy)
	lab.write("src/a.txt", "generated\n")
	lab.bash(contentCheck, nil)
	lab.expect(true)
	lab.end("clear")
	lab.startAs("two", "clear")
	lab.expect(true)
}

func TestWhatIfIsMarkedAndNotRecorded(t *testing.T) {
	lab := newContentLabWithPolicy(t, verdictPolicy)
	for _, args := range [][]string{
		{"check", lab.repo, "--write", "src/a.txt"},
		{"check", lab.repo, "--write", "src/a.txt", "--json"},
		{"fix", lab.repo, "--write", "src/a.txt"},
		{"next", lab.repo, "--write", "src/a.txt"},
		{"assert", "checked", lab.repo},
	} {
		stdout, _, code := runWithStdin(t, "", args...)
		if code != 2 || !strings.Contains(strings.ToLower(stdout), "what-if") {
			t.Errorf("%v = %d without a what-if mark:\n%s", args, code, stdout)
		}
	}
	matches, err := filepath.Glob(filepath.Join(os.Getenv(agentsession.StateRootEnv), "projects", "*", "policy-decisions", "latest.json"))
	if err != nil || len(matches) != 0 {
		t.Errorf("a what-if question was recorded: %v, %v", matches, err)
	}
	lab.expect(true)
}
