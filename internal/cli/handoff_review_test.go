//go:build !windows

package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

const (
	shopRule = "rules:\n  - id: shop\n    kind: require_command_success\n    mode: block\n    handoff: true\n    when_paths: [\"*.go\"]\n    commands: [\"go test ./...\"]\n    message: run shop tests\n"
	vetRule  = "  - id: vet\n    kind: require_command_success\n    mode: block\n    when_paths: [\"*.go\"]\n    commands: [\"go vet ./...\"]\n    message: run vet\n"
	oldTest  = "package shop\nimport \"testing\"\nfunc TestOld(t *testing.T){t.Fatal(\"missing service\")}\n"
	newShop  = "package shop\nfunc Price() int {return 1}\nfunc Other() int {return 0}\n"
	quote    = "make price exactly one"
)

// handoffLab is a session after an edit and a failed required run.
func handoffLab(t *testing.T, policy, tests, shop string, prompts ...string) *contentLab {
	t.Helper()
	lab := newContentLabWithPolicy(t, policy)
	lab.write("go.mod", "module example.test/shop\n\ngo 1.27\n")
	lab.write("shop.go", "package shop\nfunc Price() int {return 2}\nfunc Other() int {return 0}\n")
	lab.write("shop_test.go", tests)
	lab.sh("git add . && git commit -qm setup")
	lab.session = "shop"
	lab.start()
	for _, prompt := range append(prompts, "Please make price exactly one for this task.") {
		lab.prompt(prompt)
	}
	lab.edit("shop.go", shop)
	lab.fail("go test ./...")
	return lab
}

func (lab *contentLab) fail(command string) {
	lab.t.Helper()
	if out, diag, code := runWithStdin(lab.t, "", "exec", lab.repo, "--shell", "--", command); code == 0 {
		lab.t.Fatalf("expected a failure: %s %s", out, diag)
	}
}

func (lab *contentLab) handoff(args ...string) (string, int) {
	var stdout, stderr bytes.Buffer
	err := Run(append([]string{"handoff", lab.repo}, args...), "test", &stdout, &stderr)
	text := stdout.String() + stderr.String()
	if err != nil {
		text += err.Error()
	}
	return text, ExitCode(err)
}

func (lab *contentLab) run(want int, args ...string) string {
	lab.t.Helper()
	out, diag, code := runWithStdin(lab.t, "", args...)
	if code != want {
		lab.t.Fatalf("%v: exit %d, want %d: %s %s", args, code, want, out, diag)
	}
	return out
}

func TestHandoffAfterRefusal(t *testing.T) {
	tests := "package shop\nimport \"testing\"\nfunc TestPrice(t *testing.T){Price();t.Fatal(\"wrong price\")}\n"
	lab := handoffLab(t, shopRule, tests, newShop)
	if text, code := lab.handoff(); code != 2 || !strings.Contains(text, "enters Price") {
		t.Fatalf("%d %s", code, text)
	}
	lab.run(2, "done", lab.repo)
	if text, code := lab.handoff("--contradicts", "example.test/shop::TestPrice", "--task", quote); code != 0 {
		t.Fatalf("the advised step is refused: %d %s", code, text)
	}
	lab.run(3, "done", lab.repo)
	// A later refusal on the same content ends the open answer.
	if text, code := lab.handoff(); code != 2 {
		t.Fatalf("%d %s", code, text)
	}
	lab.run(2, "done", lab.repo)
	lab.stopText()
	if text := lab.stopText(); !strings.Contains(text, "Handoff refused") || !strings.Contains(text, "enters Price") {
		t.Fatalf("the reason is lost at the release: %s", text)
	}
}

func TestHandoffManyOpenTests(t *testing.T) {
	tests := "package shop\nimport (\"testing\";\"fmt\")\nfunc TestOld(t *testing.T){for i:=range 60 {t.Run(fmt.Sprintf(\"case%d\",i),func(t *testing.T){t.Fatal(\"missing\",i)})}}\n"
	lab := handoffLab(t, shopRule, tests, newShop)
	if text, code := lab.handoff(); code != 0 {
		t.Fatal(text)
	}
	out, diag, code := lab.hook("claude-stop", "Stop", nil)
	if code != 0 || !strings.Contains(out+diag, "open, not done") || !strings.Contains(out+diag, "more, see reconc done") {
		t.Fatalf("exit %d: %d and %d bytes", code, len(out), len(diag))
	}
	if text := lab.run(3, "done", lab.repo); strings.Count(text, "TestOld/case") != 60 {
		t.Fatal("done hides open tests")
	}
}

func TestHandoffBesideAnotherRule(t *testing.T) {
	lab := handoffLab(t, shopRule+vetRule, oldTest, newShop)
	if text, code := lab.handoff(); code != 0 {
		t.Fatal(text)
	}
	for _, args := range [][]string{{"next", lab.repo}, {"next", lab.repo, "--all"}} {
		text := lab.run(2, args...)
		if !strings.Contains(text, "go vet ./...") || !strings.Contains(text, "open: shop: ") || strings.Contains(text, "reconc handoff") {
			t.Errorf("%v: %s", args, text)
		}
	}
	lab.run(0, "exec", lab.repo, "--shell", "--", "go vet ./...")
	if text := lab.run(3, "next", lab.repo, "--all"); !strings.Contains(text, "open: shop: ") {
		t.Errorf("only the open point is left: %s", text)
	}
}

func TestHandoffQuotationBehindLongPrompt(t *testing.T) {
	tests := "package shop\nimport \"testing\"\nfunc TestPrice(t *testing.T){Price();t.Fatal(\"wrong price\")}\n"
	var long strings.Builder
	for i := range 12_000 {
		fmt.Fprintf(&long, "word%d ", i)
	}
	lab := handoffLab(t, shopRule, tests, newShop, long.String())
	if text, code := lab.handoff("--contradicts", "example.test/shop::TestPrice", "--task", quote); code != 0 {
		t.Fatalf("%d %s", code, text)
	}
}

func TestHandoffForVerboseRun(t *testing.T) {
	lab := handoffLab(t, strings.Replace(shopRule, "go test ./...", "go test -v ./...", 1), oldTest, newShop)
	lab.fail("go test -v ./...")
	if text, code := lab.handoff(); code != 0 {
		t.Fatalf("%d %s", code, text)
	}
}

func TestHandoffOfferNeedsNames(t *testing.T) {
	policy := strings.Replace(strings.Replace(shopRule, "go test ./...", "sh check.sh", 1), "*.go", "*.txt", 1)
	lab := newContentLabWithPolicy(t, policy)
	lab.write("check.sh", "echo broken; exit 1\n")
	lab.sh("git add . && git commit -qm setup")
	lab.session = "shop"
	lab.start()
	lab.edit("a.txt", "a\n")
	lab.fail("sh check.sh")
	text := lab.run(2, "next", lab.repo)
	if strings.Contains(text, "reconc handoff") || !strings.Contains(text, "sh check.sh") {
		t.Fatal(text)
	}
	if _, code := (&contentLab{t: t, repo: filepath.Join(lab.repo, "missing")}).handoff(); code != 1 {
		t.Fatalf("missing repository: exit %d", code)
	}
}

// Every changed byte of the binding ends the handoff.
func TestHandoffBinding(t *testing.T) {
	lab := handoffLab(t, shopRule, oldTest, newShop)
	if text, code := lab.handoff(); code != 0 {
		t.Fatal(text)
	}
	state, err := agentsession.LoadSessionState(lab.repo, "shop")
	if err != nil {
		t.Fatal(err)
	}
	valid := state.Handoffs["shop"]
	save := func(change func(*agentsession.Handoff)) {
		t.Helper()
		body, err := json.Marshal(valid)
		if err != nil {
			t.Fatal(err)
		}
		var changed agentsession.Handoff
		if err := json.Unmarshal(body, &changed); err != nil {
			t.Fatal(err)
		}
		change(&changed)
		if err := agentsession.SaveHandoff(lab.repo, "shop", "shop", changed); err != nil {
			t.Fatal(err)
		}
	}
	// Before the way of checking had a revision, the digest was that of the rule.
	evaluator, _, err := runtime.NewEvaluator().CurrentCompiledPolicyEvaluator(lab.repo)
	if err != nil {
		t.Fatal(err)
	}
	unrevised, err := runtime.CommandRuleDigest(evaluator.CommandSuccessRules()[0])
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*agentsession.Handoff){
		"earlier checks":  func(h *agentsession.Handoff) { h.RuleDigest = unrevised },
		"too old":         func(h *agentsession.Handoff) { h.Completed = h.Completed.Add(-25 * time.Hour) },
		"future":          func(h *agentsession.Handoff) { h.Completed = h.Completed.Add(time.Hour) },
		"other content":   func(h *agentsession.Handoff) { h.Content = strings.Repeat("0", len(h.Content)) },
		"other start":     func(h *agentsession.Handoff) { h.Start = strings.Repeat("0", len(h.Start)) },
		"other rule":      func(h *agentsession.Handoff) { h.RuleDigest = strings.Repeat("0", len(h.RuleDigest)) },
		"other command":   func(h *agentsession.Handoff) { h.Command = "go test ." },
		"no observation":  func(h *agentsession.Handoff) { h.Points[0].Observation = "" },
		"without a point": func(h *agentsession.Handoff) { h.Points = nil },
	} {
		save(change)
		if _, _, code := runWithStdin(t, "", "done", lab.repo); code != 2 {
			t.Errorf("%s: exit %d", name, code)
		}
	}
	save(func(*agentsession.Handoff) {})
	lab.run(3, "done", lab.repo)
	// Once the host names the failing tests, each of them needs its point.
	fields := map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "go test ./..."}, "tool_use_id": "named"}
	lab.hook("claude-pre-tool-use", "PreToolUse", fields)
	fields["error"] = "Exit code 1\n--- FAIL: TestOld (0.00s)\n    shop_test.go:3: missing service\nFAIL\nFAIL\texample.test/shop\t0.1s\nFAIL"
	lab.hook("claude-post-tool-use-failure", "PostToolUseFailure", fields)
	lab.run(3, "done", lab.repo)
	save(func(h *agentsession.Handoff) { h.Points[0].Test = "example.test/shop::TestElse" })
	lab.run(2, "done", lab.repo)
}

func TestHandoffRefusesOtherFailures(t *testing.T) {
	for _, tc := range []struct{ name, tests, shop, want string }{
		{"different", "package shop\nimport \"testing\"\nvar price = 2\nfunc TestPrice(t *testing.T){t.Fatal(price, Price())}\n", newShop, "different failure. Earlier: shop_test.go:4: 2 2. Now: shop_test.go:4: 2 1"},
		{"unstable", "package shop\nimport (\"testing\";\"time\")\nfunc TestOld(t *testing.T){t.Fatal(time.Now().UnixNano())}\n", newShop, "TestOld: diagnostic varies across runs"},
		{"new", "package shop\nimport \"testing\"\nfunc TestPrice(t *testing.T){if Other()!=0{t.Fatal(\"broke\")}}\n", "package shop\nfunc Price() int {return 2}\nfunc Other() int {return 1}\n", "passed before"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lab := handoffLab(t, shopRule, tc.tests, tc.shop)
			if text, code := lab.handoff(); code != 2 || !strings.Contains(text, tc.want) {
				t.Fatalf("%d %s", code, text)
			}
			lab.run(2, "done", lab.repo)
		})
	}
}

// A child of Codex has no start of its own that a handoff could use.
func TestCodexChildGetsNoHandoffOffer(t *testing.T) {
	lab := handoffLab(t, shopRule, oldTest, newShop)
	if _, err := os.Stat(lab.repo); err != nil {
		t.Fatal(err)
	}
	edit := `{"session_id":"shop","agent_id":"child","turn_id":"one","hook_event_name":"PostToolUse","tool_name":"apply_patch","tool_input":{"command":"*** Begin Patch\n*** Update File: shop.go\n@@\n-a\n+b\n*** End Patch"},"tool_use_id":"e"}`
	runWithStdin(t, edit, "hook", "runtime", "codex-post-tool-use", lab.repo)
	run := `{"session_id":"shop","agent_id":"child","turn_id":"one","hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"go test ./..."},"tool_use_id":"r","tool_response":{"output":"--- FAIL: TestOld (0.00s)\n    shop_test.go:3: missing service\nFAIL\nFAIL\texample.test/shop\t0.1s\n","exit_code":1}}`
	before := strings.NewReplacer("PostToolUse", "PreToolUse", `,"tool_response"`, `,"ignored"`).Replace(run)
	runWithStdin(t, before, "hook", "runtime", "codex-pre-tool-use", lab.repo)
	runWithStdin(t, run, "hook", "runtime", "codex-post-tool-use", lab.repo)
	out, diag, _ := runWithStdin(t, `{"session_id":"shop","agent_id":"child","turn_id":"one","hook_event_name":"SubagentStop"}`, "hook", "runtime", "codex-subagent-stop", lab.repo)
	if !strings.Contains(out, "TestOld") || strings.Contains(out+diag, "reconc handoff") {
		t.Fatalf("%s %s", out, diag)
	}
}
