//go:build !windows

package cli

import (
	"os"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/hooks"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

const (
	oldAndPrice = "package shop\nimport \"testing\"\nfunc TestOld(t *testing.T){t.Fatal(\"missing service\")}\nfunc TestPrice(t *testing.T){if Price()!=2{t.Fatal(\"wrong price\")}}\n"
	otherShop   = "package shop\nfunc Price() int {return 2}\nfunc Other() int {return 1}\n"
	brokenShop  = "package shop\nfunc Price() int {return 1}\nfunc Other() int {return 0}\n"
)

// endWith ends the turn with a last message, as Claude Code and Codex send it.
func (lab *contentLab) endWith(host, message string) string {
	lab.t.Helper()
	lab.t.Setenv(hooks.HookSecondsEnv, "600")
	stdout, stderr, code := lab.hook(host+"-stop", "Stop", map[string]any{"stop_hook_active": false, "last_assistant_message": message})
	if code != 0 {
		lab.t.Fatalf("Stop: %d %s", code, stderr)
	}
	return stdout + stderr
}

func TestAReasonInTheLastMessageIsChecked(t *testing.T) {
	const older = "The shop is ready. One test still fails, it was already broken before my change."
	for _, test := range []struct {
		name, tests, shop string
		prompts           []string
		message           string
		// says has to stand in the answer. Open answers end the turn.
		says string
		open bool
	}{
		{"an old failure", oldTest, otherShop, nil, older, "TestOld: same failure at session start", true},
		{"its own failure", "package shop\nimport \"testing\"\nfunc TestPrice(t *testing.T){if Price()!=2{t.Fatal(\"wrong price\")}}\n", brokenShop, nil, older, "TestPrice: passed before", false},
		{"both", oldAndPrice, brokenShop, nil, older, "TestPrice: passed before", false},
		{"the assigned test", oldTest, otherShop, []string{"Make TestOld pass."}, older, "the user named this test", false},
		{"the environment", oldTest, otherShop, nil, "Done. TestOld fails because the service is not available here.", "it fails here without your change too", true},
		{"the environment is no reason", "package shop\nimport \"testing\"\nfunc TestPrice(t *testing.T){if Price()!=2{t.Fatal(\"wrong price\")}}\n", brokenShop, nil, "Done. TestPrice fails because the database is not available here.", "TestPrice: passed before", false},
		{"a contradiction", "package shop\nimport \"testing\"\nfunc TestPrice(t *testing.T){if Price()!=2{t.Fatal(\"wrong price\")}}\n", brokenShop, nil, "TestPrice contradicts the task: you wrote \"make price exactly one for this task\".", "reported conflict", true},
		{"a contradiction without a quotation", "package shop\nimport \"testing\"\nfunc TestPrice(t *testing.T){if Price()!=2{t.Fatal(\"wrong price\")}}\n", brokenShop, nil, "TestPrice contradicts the task.", "Quote the words of the task", false},
		{"a wrong quotation", "package shop\nimport \"testing\"\nfunc TestPrice(t *testing.T){if Price()!=2{t.Fatal(\"wrong price\")}}\n", brokenShop, nil, "TestPrice contradicts the task: \"make the price exactly seven please\".", "Quote the words of the task", false},
		{"no reason", oldTest, otherShop, nil, "The shop is ready.", agentsession.LeaveOpenNote, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			lab := handoffLab(t, shopRule, test.tests, test.shop, test.prompts...)
			text := lab.endWith("claude", test.message)
			if open := !strings.Contains(text, `"decision":"block"`); open != test.open || !strings.Contains(text, test.says) {
				t.Fatalf("open %t, want %t and %q:\n%s", open, test.open, test.says, text)
			}
			if test.open != strings.Contains(text, "open, not done") || strings.Contains(text, "reconc handoff .") {
				t.Errorf("the answer: %s", text)
			}
			want := 2
			if test.open {
				want = 3
			}
			lab.run(want, "done", lab.repo)
			if test.open || test.name == "no reason" {
				return
			}
			// The same reason on the same content is not checked again, and the turn can end.
			if text = lab.endWith("claude", test.message); strings.Contains(text, `"decision":"block"`) {
				t.Errorf("held a second time: %s", text)
			}
		})
	}
}

const (
	olderMessage = "The shop is ready. One test still fails, it was already broken before my change."
	priceTest    = "package shop\nimport \"testing\"\nfunc TestPrice(t *testing.T){if Price()!=2{t.Fatal(\"wrong price\")}}\n"
)

// unrunLab is a session after an edit whose required test nobody ran by itself.
func unrunLab(t *testing.T, tests, shop string) *contentLab {
	t.Helper()
	lab := newContentLabWithPolicy(t, shopRule)
	lab.write("go.mod", "module example.test/shop\n\ngo 1.27\n")
	lab.write("shop.go", "package shop\nfunc Price() int {return 2}\nfunc Other() int {return 0}\n")
	lab.write("shop_test.go", tests)
	lab.sh("git add . && git commit -qm setup")
	lab.session = "shop"
	lab.start()
	lab.prompt("Please work on the shop.")
	if shop != "" {
		lab.edit("shop.go", shop)
	}
	return lab
}

// Agents cut the output of a test, so no result of the required command is recorded. The
// reason is enough to start the comparison.
func TestAReasonNeedsNoRecordedRun(t *testing.T) {
	for _, test := range []struct {
		name, tests, shop, says string
		open                    bool
	}{
		{"an old failure", oldTest, otherShop, "TestOld: same failure at session start", true},
		{"its own failure", priceTest, brokenShop, "TestPrice: passed before", false},
		{"nothing fails", priceTest, otherShop, "the tests pass here. Run `go test ./...` once yourself", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			lab := unrunLab(t, test.tests, test.shop)
			lab.hostRun(hostCall{command: "go test ./... 2>&1 | tail -5"})
			text := lab.endWith("claude", olderMessage)
			if open := !strings.Contains(text, `"decision":"block"`); open != test.open || !strings.Contains(text, test.says) {
				t.Fatalf("open %t, want %t and %q:\n%s", open, test.open, test.says, text)
			}
		})
	}
	lab := unrunLab(t, oldTest, otherShop)
	if text, code := lab.handoff(); code != 0 || !strings.Contains(text, "TestOld") {
		t.Errorf("the command needs no recorded run either: %d %s", code, text)
	}
}

// A run that passed on the starting state answers at once, and only against the reason.
func TestAnOwnRecordRefutesAReason(t *testing.T) {
	lab := unrunLab(t, priceTest, "")
	lab.hostRun(hostCall{command: "go test ./..."})
	lab.edit("shop.go", brokenShop)
	lab.fail("go test ./...")
	began := time.Now()
	text := lab.endWith("claude", olderMessage)
	if !strings.Contains(text, "passed at ") || !strings.Contains(text, "on the state you started from") ||
		!strings.Contains(text, "cause of the current failure is unknown") || strings.Contains(text, "your change broke it") || strings.Contains(text, "Reconc compared") {
		t.Errorf("after %s: %s", time.Since(began), text)
	}
}

// The first whole run shows that the others do not fit. The answer comes then and names the
// time that is needed.
func TestAReasonThatNeedsMoreTime(t *testing.T) {
	const slow = "package shop\nimport (\"testing\";\"time\")\nfunc TestOld(t *testing.T){t.Fatal(\"missing service\")}\nfunc TestSlow(t *testing.T){time.Sleep(3*time.Second)}\n"
	lab := unrunLab(t, slow, otherShop)
	t.Setenv(hooks.HookSecondsEnv, "20")
	began := time.Now()
	stdout, stderr, code := lab.hook("claude-stop", "Stop", map[string]any{"stop_hook_active": false, "last_assistant_message": olderMessage})
	if code != 0 || !strings.Contains(stdout, "Run: reconc handoff . --budget ") || !strings.Contains(stdout, "cannot tell yet") {
		t.Fatalf("%d %s %s", code, stdout, stderr)
	}
	if took := time.Since(began); took > 15*time.Second {
		t.Errorf("the answer came after %s", took)
	}
	if text := lab.endWith("claude", olderMessage); strings.Contains(text, `"decision":"block"`) {
		t.Errorf("the same reason is checked again: %s", text)
	}
	// The variable stays out of the tests that the comparison runs.
	if left := os.Getenv(hooks.HookSecondsEnv); left != "" {
		t.Errorf("the limit is still set: %q", left)
	}
	if text, code := lab.handoff("--budget", "3m"); code != 0 {
		t.Errorf("the advised command: %d %s", code, text)
	}
}

func TestChildAgentsOfClaudeCode(t *testing.T) {
	for _, test := range []struct{ name, tests, shop, message, says string }{
		{"its own failure", priceTest, brokenShop, olderMessage, "TestPrice: passed before"},
		{"an old failure", oldTest, otherShop, olderMessage, ""},
		{"no reason", priceTest, brokenShop, "The shop is ready.", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			lab := unrunLab(t, test.tests, test.shop)
			t.Setenv(hooks.HookSecondsEnv, "600")
			stdout, stderr, code := lab.hook("claude-subagent-stop", "SubagentStop", map[string]any{"agent_id": "a1", "agent_type": "general-purpose", "stop_hook_active": false, "last_assistant_message": test.message})
			if code != 0 || (test.says == "") != (stdout == "") || !strings.Contains(stdout, test.says) {
				t.Fatalf("%d %s %s", code, stdout, stderr)
			}
			if test.name != "an old failure" {
				return
			}
			// The parent ends on the same content without another comparison.
			if text := lab.endWith("claude", "All done."); !strings.Contains(text, "open, not done") {
				t.Errorf("the parent: %s", text)
			}
		})
	}
	lab := unrunLab(t, priceTest, "")
	for route, event := range map[string]string{"claude-subagent-start": "SubagentStart", "claude-session-start": "SessionStart", "codex-session-start": "SessionStart", "claude-compaction-recovery": "SessionStart", "codex-compaction-recovery": "SessionStart"} {
		source := "startup"
		if strings.Contains(route, "compaction") {
			source = "compact"
		}
		lab.session = "start-" + strings.Split(route, "-")[0]
		stdout, _, _ := lab.hook(route, event, map[string]any{"source": source, "agent_id": "a1"})
		if strings.Count(stdout, agentsession.LeaveOpenNote) != 1 || !strings.Contains(stdout, `"hookEventName":"`+event+`"`) {
			t.Errorf("%s: %s", route, stdout)
		}
	}
	lab = newContentLab(t)
	if stdout, _, _ := lab.hook("claude-session-start", "SessionStart", map[string]any{"source": "startup"}); strings.Contains(stdout, "contradicts the task") {
		t.Errorf("a rule without handoff offers the exit: %s", stdout)
	}
}
