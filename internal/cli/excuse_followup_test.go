//go:build !windows

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/hooks"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

func TestReasonAfterHold(t *testing.T) {
	for _, scenario := range []string{"unrun", "pipe", "worktree"} {
		t.Run(scenario, func(t *testing.T) {
			lab := unrunLab(t, oldTest, "")
			if scenario == "worktree" {
				back := lab.worktree()
				lab.bash("ls", nil)
				lab.edit("shop.go", otherShop)
				lab.fail("go test ./...")
				back()
			} else {
				lab.edit("shop.go", otherShop)
				if scenario == "pipe" {
					lab.bash("go test ./... 2>&1 | tail -5", nil)
				}
			}
			if held := lab.endWith("claude", "Ready."); !strings.Contains(held, `"decision":"block"`) || scenario == "worktree" && !strings.Contains(held, agentsession.LeaveOpenNote) {
				t.Fatal(held)
			}
			t.Setenv(hooks.HookSecondsEnv, "600")
			out, diag, code := lab.hook("claude-stop", "Stop", map[string]any{"stop_hook_active": true, "last_assistant_message": olderMessage})
			if code != 0 || !strings.Contains(out+diag, "TestOld: same failure at session start") || !strings.Contains(out+diag, "open, not done") {
				t.Fatalf("second stop: %d %s %s", code, out, diag)
			}
		})
	}
}

func TestWorktreeKeepsProjectAssignment(t *testing.T) {
	lab := unrunLab(t, oldTest, "")
	lab.prompt("Please fix TestOld.")
	back := lab.worktree()
	lab.bash("ls", nil)
	lab.edit("shop.go", otherShop)
	lab.fail("go test ./...")
	back()
	if text := lab.endWith("claude", olderMessage); !strings.Contains(text, "the user named this test") || !strings.Contains(text, `"decision":"block"`) {
		t.Fatal(text)
	}
}

func TestReasonKeepsItsSession(t *testing.T) {
	lab := unrunLab(t, oldTest, otherShop)
	first := lab.session
	lab.session = "second"
	lab.start()
	lab.prompt("Repair TestOld.")
	if err := checkExcuse(t.Context(), agentsession.ExcuseCheck{Root: lab.repo, SessionID: first, Rule: "shop", Budget: time.Minute}); err != nil {
		t.Fatal(err)
	}
	id, second, err := agentsession.InspectActiveSessionState(lab.repo)
	if err != nil || id != lab.session || len(second.Handoffs) != 0 {
		t.Fatalf("other session changed: %q, %v, %v", id, second.Handoffs, err)
	}
	lab.session = first
	if text := lab.endWith("claude", "Ready."); !strings.Contains(text, "TestOld: same failure at session start") {
		t.Fatal(text)
	}
	lab.edit("shop.go", brokenShop)
	if text := lab.endWith("claude", "Ready."); !strings.Contains(text, `"decision":"block"`) {
		t.Fatal(text)
	}
}

func TestRefusalKeepsDiagnosticsOutOfSession(t *testing.T) {
	const marker = "private-test-value"
	lab := unrunLab(t, strings.Replace(priceTest, "wrong price", "API_KEY="+marker, 1), brokenShop)
	if text := lab.endWith("claude", olderMessage); !strings.Contains(text, "TestPrice: passed before") {
		t.Fatal(text)
	}
	state, err := agentsession.LoadSessionState(lab.repo, lab.session)
	if err != nil {
		t.Fatal(err)
	}
	if reason := state.Handoffs["shop"].Refusal; !strings.Contains(reason, "passed before") || strings.Contains(reason, marker) {
		t.Fatal("missing or unsafe recorded refusal")
	}
}

func TestServiceCanDisappearAfterAPass(t *testing.T) {
	service := filepath.Join(t.TempDir(), "service")
	if err := os.WriteFile(service, []byte("up"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := fmt.Sprintf("package shop\nimport (\"testing\";\"os\")\nfunc TestOld(t *testing.T){if _, err := os.Stat(%q); err != nil {t.Fatal(\"missing service\")}}\n", service)
	const command = "go test -count=1 ./..."
	lab := newContentLabWithPolicy(t, strings.Replace(shopRule, "go test ./...", command, 1))
	lab.write("go.mod", "module example.test/shop\n\ngo 1.27\n")
	lab.write("shop.go", newShop)
	lab.write("shop_test.go", tests)
	lab.sh("git add . && git commit -qm setup")
	lab.session = "shop"
	lab.start()
	lab.bash(command, nil)
	lab.edit("shop.go", otherShop)
	if err := os.Remove(service); err != nil {
		t.Fatal(err)
	}
	lab.fail(command)
	earlier := lab.endWith("claude", olderMessage)
	if !strings.Contains(earlier, "Recorded result:") || strings.Contains(earlier, "your change broke it") {
		t.Fatal(earlier)
	}
	text := lab.endWith("claude", "TestOld fails because the service is not available here.")
	if !strings.Contains(text, "it fails here without your change too") || strings.Contains(text, "your change broke it") {
		t.Fatal(text)
	}
}
