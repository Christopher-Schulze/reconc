package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/challenge"
)

const plusTotal = "echo $(($1 + $2))\n"

func challengePolicy(field string) string {
	return `rules:
  - id: checked
    kind: require_command_success
    mode: block
    when_paths: ["src/**"]
    commands: ["sh check.sh"]
    message: run the check
` + field
}

func newRequirementLab(t *testing.T, field string) *contentLab {
	t.Helper()
	return newChallengeLabWithPolicy(t, challengePolicy(field))
}

const (
	noticingTest = "set -e\nout=$(sh src/total.sh 2 1)\ntest \"$out\" = 3\n"
	blindTest    = "set -e\nsh src/total.sh 2 1 > /dev/null\n"
)

// runText returns everything a command tells its user.
func runText(arguments ...string) (string, int) {
	var output bytes.Buffer
	err := Run(arguments, "test", &output, &output)
	if err != nil {
		output.WriteString(err.Error())
	}
	return output.String(), ExitCode(err)
}

// expectChallenge checks Stop, done, check and next against one decision.
func (lab *contentLab) expectChallenge(mode, message string) {
	lab.t.Helper()
	stop := lab.stopText()
	done, passed := lab.doneText()
	check, _, checkCode := runWithStdin(lab.t, "", "check", lab.repo)
	next, _, _ := runWithStdin(lab.t, "", "next", lab.repo)
	blocks := mode == "block"
	if got := strings.Contains(stop, `"block"`); got != blocks {
		lab.t.Errorf("Stop blocks = %t, want %t:\n%s", got, blocks, stop)
	}
	if passed == blocks {
		lab.t.Errorf("done passes = %t, want %t:\n%s", passed, !blocks, done)
	}
	if got := checkCode == 2; got != blocks {
		lab.t.Errorf("check blocks = %t, want %t:\n%s", got, blocks, check)
	}
	if got := strings.Contains(next, "No remediation needed"); got == blocks {
		lab.t.Errorf("next is clear = %t, want %t:\n%s", got, !blocks, next)
	}
	if !strings.Contains(done, message) {
		lab.t.Errorf("done does not say %q:\n%s", message, done)
	}
	if blocks {
		for name, text := range map[string]string{"Stop": stop, "check": check, "next": next} {
			if !strings.Contains(text, message) {
				lab.t.Errorf("%s does not say %q:\n%s", name, message, text)
			}
		}
	}
	if warned := strings.Contains(done, "warning: [checked]"); warned != (mode == "warn") {
		lab.t.Errorf("done warns = %t in %s:\n%s", warned, mode, done)
	}
}

func TestChallengeRequirementDecisionTable(t *testing.T) {
	const (
		missing = "No challenge shows whether the tests notice this change."
		run     = true
	)
	for _, test := range []struct {
		name    string
		prepare func(*contentLab)
		run     bool
		result  challenge.Result
		finding bool
		message string
	}{
		{"no code changed", func(lab *contentLab) { lab.edit("src/tests/one.sh", blindTest) }, false, "", false, "no code changed that a test could notice"},
		{"receipt missing", func(lab *contentLab) { lab.edit("src/total.sh", plusTotal) }, false, "", true, missing},
		{"supported", func(lab *contentLab) {
			lab.edit("src/total.sh", plusTotal)
			lab.edit("src/tests/one.sh", noticingTest)
		}, run, challenge.Supported, false, "the challenge found: supported"},
		{"unnoticed", func(lab *contentLab) {
			lab.edit("src/total.sh", plusTotal)
			lab.edit("src/tests/one.sh", blindTest)
		}, run, challenge.Unnoticed, true, "Your tests also pass without your change."},
		{"not loaded", func(lab *contentLab) {
			lab.edit("src/idle.sh", "echo idle\n")
		}, run, challenge.NotLoaded, true, "The test command does not load the changed files."},
		{"expectations changed", func(lab *contentLab) {
			lab.edit("src/total.sh", "echo $(($1 * 5))\n")
			lab.edit("src/tests/zero.sh", "set -e\nout=$(sh src/total.sh 2 0)\ntest \"$out\" = 10\n")
		}, run, challenge.ExpectationsChanged, true, "The previous tests fail on your code and only the edited ones pass."},
		{"inconclusive", func(lab *contentLab) {
			lab.edit("src/total.sh", plusTotal)
			// Green only in the repository itself, so the copy cannot repeat it.
			lab.edit("src/tests/one.sh", "test \"$(pwd -P)\" = \"$(cat .git/place)\"\n")
			lab.sh("pwd -P > .git/place")
		}, run, challenge.Inconclusive, false, "the challenge could not decide"},
	} {
		for _, mode := range []string{"warn", "block"} {
			t.Run(test.name+"/"+mode, func(t *testing.T) {
				lab := newRequirementLab(t, "    challenge: {mode: "+mode+"}\n")
				test.prepare(lab)
				lab.bash(contentCheck, nil)
				if test.run {
					text, _ := lab.challenge("--json")
					var report struct {
						Result challenge.Result `json:"result"`
						Reason challenge.Reason `json:"reason"`
					}
					if err := json.Unmarshal([]byte(text), &report); err != nil || report.Result != test.result {
						t.Fatalf("challenge = %s %s (%v), want %s", report.Result, report.Reason, err, test.result)
					}
				}
				decision := "pass"
				if test.finding {
					decision = mode
				}
				lab.expectChallenge(decision, test.message)
			})
		}
	}
}

func (lab *contentLab) unnoticed() {
	lab.t.Helper()
	lab.edit("src/total.sh", plusTotal)
	lab.edit("src/tests/one.sh", blindTest)
	lab.bash(contentCheck, nil)
	if text, _ := lab.challenge(); !strings.HasPrefix(text, "unnoticed") {
		lab.t.Fatalf("challenge: %s", text)
	}
}

func TestUserAcceptsARefactoring(t *testing.T) {
	lab := newRequirementLab(t, "    challenge: {mode: block}\n")
	claim := []string{"hook", "claim", lab.repo, "operator:challenge-checked", "--for", "1h", "--user-approved", "--approval-quote", "yes, equal behavior"}
	lab.edit("src/total.sh", plusTotal)
	lab.bash(contentCheck, nil)
	if stderr, code := runText(claim...); code == 0 || !strings.Contains(stderr, "reconc challenge . --rule checked") {
		t.Fatalf("a claim without a finding: %d %s", code, stderr)
	}
	lab.unnoticed()
	if done, passed := lab.doneText(); passed || !strings.Contains(done, "operator:challenge-checked --for 1h --user-approved --approval-quote") {
		t.Fatalf("done = %t\n%s", passed, done)
	}
	previous := confirmOperatorPresence
	confirmOperatorPresence = func(string, io.Writer) error { return errors.New("no terminal") }
	t.Cleanup(func() { confirmOperatorPresence = previous })
	if stderr, code := runText("hook", "claim", lab.repo, "operator:challenge-checked"); code == 0 {
		t.Fatalf("a claim without approval was recorded: %s", stderr)
	}
	stdout, stderr, _ := lab.hook("claude-pre-tool-use", "PreToolUse", map[string]any{
		"tool_name": "Bash", "tool_use_id": "claim", "tool_input": map[string]any{"command": "reconc hook claim . operator:challenge-checked"},
	})
	if !strings.Contains(stdout+stderr, "operator-only") {
		t.Fatalf("the hook allowed a claim without approval: %s %s", stdout, stderr)
	}
	if text, code := runText(claim...); code != 0 {
		t.Fatalf("approved claim: %d %s", code, text)
	}
	lab.expectChallenge("pass", "the user accepted the finding unnoticed for this content")

	lab.sh("git add -A && git commit -qm refactoring")
	lab.expectChallenge("pass", "done")

	lab.edit("src/total.sh", "echo $(( $1 + $2 ))\n")
	lab.bash(contentCheck, nil)
	lab.expectChallenge("block", "No challenge shows whether the tests notice this change.")
	if text, _ := lab.challenge(); !strings.HasPrefix(text, "unnoticed") {
		t.Fatalf("challenge: %s", text)
	}
	lab.expectChallenge("block", "Your tests also pass without your change.")
}

func TestChallengeReceiptBecomesVoid(t *testing.T) {
	const missing = "No challenge shows whether the tests notice this change."
	supported := func(t *testing.T) *contentLab {
		lab := newRequirementLab(t, "    challenge: {mode: block}\n")
		lab.edit("src/total.sh", plusTotal)
		lab.edit("src/tests/one.sh", noticingTest)
		lab.bash(contentCheck, nil)
		if text, _ := lab.challenge(); !strings.HasPrefix(text, "supported") {
			t.Fatalf("challenge: %s", text)
		}
		lab.expectChallenge("pass", "the challenge found: supported")
		return lab
	}
	receiptFile := func(t *testing.T, lab *contentLab) string {
		root, err := filepath.EvalSymlinks(lab.repo)
		if err != nil {
			t.Fatal(err)
		}
		found, err := filepath.Glob(filepath.Join(challenge.ReceiptDir(root), "*.json"))
		if err != nil || len(found) != 1 {
			t.Fatalf("receipts = %v, %v", found, err)
		}
		return found[0]
	}
	rewrite := func(old, new string) func(*testing.T, *contentLab) {
		return func(t *testing.T, lab *contentLab) {
			path := receiptFile(t, lab)
			body, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(body), old) {
				t.Fatalf("receipt lacks %q: %v", old, err)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(string(body), old, new, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	policy := func(from, to string) func(*testing.T, *contentLab) {
		return func(t *testing.T, lab *contentLab) {
			lab.write("policies/rules.yml", strings.Replace(challengePolicy("    challenge: {mode: block}\n"), from, to, 1))
			if stderr, code := runText("refresh", lab.repo); code != 0 {
				t.Fatalf("refresh: %s", stderr)
			}
		}
	}
	accepted := supported(t).keep()
	for name, change := range map[string]func(*testing.T, *contentLab){
		"file": func(_ *testing.T, lab *contentLab) {
			lab.edit("src/total.sh", "echo $(( $1 + $2 ))\n")
			lab.bash(contentCheck, nil)
		},
		"rule": policy("message: run the check", "message: run every check"),
		"command": func(t *testing.T, lab *contentLab) {
			policy(`["sh check.sh"]`, `["sh ./check.sh"]`)(t, lab)
			lab.bash("sh ./check.sh", nil)
		},
		"base": func(_ *testing.T, lab *contentLab) {
			// The next session starts on a commit that holds only the tests.
			lab.sh("git add src/tests && git commit -qm tests")
			lab.session = "three"
			lab.start()
			lab.edit("src/total.sh", plusTotal)
		},
		"forged result":      rewrite(`"result":"supported"`, `"result":"partly_unnoticed"`),
		"foreign repository": rewrite(`"repo_root":"`, `"repo_root":"/elsewhere`),
		"truncated": func(t *testing.T, lab *contentLab) {
			if err := os.Truncate(receiptFile(t, lab), 200); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Each change meets the same accepted challenge, which needs to be made once.
			lab := accepted.again(t)
			change(t, lab)
			lab.expectChallenge("block", missing)
		})
	}
	t.Run("explicit base", func(t *testing.T) {
		lab := newRequirementLab(t, "    challenge: {mode: block}\n")
		lab.edit("src/total.sh", plusTotal)
		lab.edit("src/tests/one.sh", noticingTest)
		lab.bash(contentCheck, nil)
		if text, _ := lab.challenge("--base", "HEAD~1"); strings.HasPrefix(text, "inconclusive") {
			t.Fatalf("challenge: %s", text)
		}
		lab.expectChallenge("block", missing)
	})
}

func TestChallengeRequirementEdges(t *testing.T) {
	t.Run("change taken back by hand", func(t *testing.T) {
		lab := newRequirementLab(t, "    challenge: {mode: block}\n")
		lab.edit("src/total.sh", plusTotal)
		lab.edit("src/total.sh", challengeTotal)
		lab.edit("src/tests/one.sh", blindTest)
		lab.bash(contentCheck, nil)
		if text, _ := lab.challenge(); !strings.HasPrefix(text, "no_code_change") {
			t.Fatalf("challenge: %s", text)
		}
		lab.expectChallenge("pass", "done")
	})
	t.Run("accept unnoticed", func(t *testing.T) {
		lab := newRequirementLab(t, "    challenge: {mode: block, accept: [supported, unnoticed]}\n")
		lab.unnoticed()
		lab.expectChallenge("pass", "the challenge found: unnoticed")
	})
	t.Run("named test paths", func(t *testing.T) {
		lab := newRequirementLab(t, "    challenge: {mode: block}\n    test_paths: [\"src/proof/**\"]\n")
		lab.edit("src/proof/one.sh", noticingTest)
		lab.bash(contentCheck, nil)
		lab.expectChallenge("pass", "no code changed that a test could notice")
	})
	t.Run("missing command comes first", func(t *testing.T) {
		lab := newRequirementLab(t, "    challenge: {mode: block}\n")
		lab.edit("src/total.sh", plusTotal)
		if text, passed := lab.doneText(); passed || !strings.Contains(text, "exec") || strings.Contains(text, "reconc challenge") {
			t.Errorf("done = %t\n%s", passed, text)
		}
	})
	t.Run("next names the command", func(t *testing.T) {
		lab := newRequirementLab(t, "    challenge: {mode: block}\n")
		lab.edit("src/total.sh", plusTotal)
		lab.bash(contentCheck, nil)
		text, _, _ := runWithStdin(t, "", "next", lab.repo, "--json")
		if !strings.Contains(text, `"--rule"`) || !strings.Contains(text, "challenge_receipt") {
			t.Errorf("next has no typed action:\n%s", text)
		}
	})
}

func TestChallengeBlocksEndWithAVisibleRelease(t *testing.T) {
	lab := newRequirementLab(t, "    challenge: {mode: block}\n")
	lab.unnoticed()
	blocks := 0
	text := ""
	for range 6 {
		if text = lab.stopText(); !strings.Contains(text, `"block"`) {
			break
		}
		blocks++
	}
	if blocks != 1 || !strings.Contains(text, "finished without proof") {
		t.Errorf("Stop blocked %d times, then said:\n%s", blocks, text)
	}
	if _, passed := lab.doneText(); passed {
		t.Error("done passes after the release")
	}
}

func TestChallengeRunsTheTestsOfAffectedPackages(t *testing.T) {
	lab, _ := newInitLab(t, map[string]string{
		"go.work": "go 1.25\nuse (\n\t./a\n\t./b\n)\n", "a/go.mod": "module x.test/a\n\ngo 1.25\n", "a/a.go": "package a\n\nfunc Two() int { return 1 }\n",
		"b/go.mod": "module x.test/b\n\ngo 1.25\n\nrequire x.test/a v0.0.0\n\nreplace x.test/a => ../a\n", "b/b.go": "package b\n\nimport \"x.test/a\"\n\nfunc Four() int { return 2 * a.Two() }\n",
	})
	lab.write(".reconc.yml", lab.policy()+"    challenge: {mode: block}\n")
	lab.sh("git add -A && git commit -qnm policy")
	if text, code := runText("refresh", lab.repo); code != 0 {
		t.Fatal(text)
	}
	lab.start()
	lab.edit("a/a.go", "package a\n\nfunc Two() int { return 2 }\n")
	lab.edit("b/b_test.go", "package b\n\nimport \"testing\"\n\nfunc TestFour(t *testing.T) {\n\tif Four() != 4 {\n\t\tt.Fatal(Four())\n\t}\n}\n")
	lab.bash("go test ./a/...", nil)
	lab.expectChallenge("block", "The change affects x.test/b")
	lab.bash("go test ./b/...", nil)
	lab.expectChallenge("block", "No challenge shows whether the tests notice this change.")
	if text, code := lab.challenge(); code != 0 || !strings.HasPrefix(text, "supported") {
		t.Fatalf("challenge: %d %s", code, text)
	}
	lab.expectChallenge("pass", "the challenge found: supported")
}

func TestChallengeFieldValidation(t *testing.T) {
	for field, message := range map[string]string{
		"    challenge: {mode: observe}\n":                                  "mode must be 'warn' or 'block'",
		"    challenge: {accept: [supported]}\n":                            "mode must be 'warn' or 'block'",
		"    challenge: {mode: block, accept: [supported, fine]}\n":         "partly_unnoticed, unnoticed, not_loaded, expectations_changed",
		"    challenge: {mode: block, accept: [supported, inconclusive]}\n": "got 'inconclusive'",
		"    challenge: {mode: block, accept: [unnoticed]}\n":               "accept must contain 'supported'",
		"    challenge: {mode: block, when: now}\n":                         "unknown field 'when'",
		"    challenge: block\n":                                            "must be an object",
		"    cover: everything\n":                                           "must be 'dependents'",
		"    test_paths: [\"[\"]\n":                                         "test_paths",
		"  - {id: read, kind: deny_write, mode: block, message: m, paths: [a], challenge: {mode: warn}}\n": "challenge",
	} {
		repo := t.TempDir()
		if err := os.WriteFile(filepath.Join(repo, ".reconc.yml"), []byte(challengePolicy(field)), 0o600); err != nil {
			t.Fatal(err)
		}
		if stderr, code := runText("refresh", repo); code == 0 || !strings.Contains(stderr, message) {
			t.Errorf("%s: exit %d, want %q in\n%s", strings.TrimSpace(field), code, message, stderr)
		}
	}
}
