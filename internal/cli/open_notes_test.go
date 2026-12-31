//go:build !windows

package cli

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// noteLab is a repository whose last turn made a test fail and ended.
func noteLab(t *testing.T, commit bool) *contentLab {
	t.Helper()
	lab := newContentLabWithPolicy(t, shopRule)
	lab.write("go.mod", "module example.test/shop\n\ngo 1.27\n")
	lab.write("shop.go", shopWith("2", "0"))
	lab.write("shop_test.go", priceTest)
	lab.sh("git add -f . .reconc && git commit -qm setup && git branch base && git checkout -qb feature")
	lab.session = "first"
	lab.start()
	lab.prompt("Work on the shop.")
	lab.edit("shop.go", shopWith("1", "0"))
	lab.red()
	if commit {
		lab.sh("git commit -qam red")
		lab.red()
	}
	lab.leave()
	return lab
}

func shopWith(price, other string) string {
	return "package shop\n\n// Price is two.\nfunc Price() int { return " + price + " }\n\n// Other does something else.\nfunc Other() int { return " + other + " }\n"
}

// leave ends the turn although the test is red: the second Stop releases it.
func (lab *contentLab) leave() {
	lab.t.Helper()
	for range 3 {
		if text := lab.endWith("claude", "I stop here."); !strings.Contains(text, `"decision":"block"`) {
			return
		}
	}
	lab.t.Fatal("the turn does not end")
}

func (lab *contentLab) noted(want bool, where string) {
	lab.t.Helper()
	text := lab.run(0, "status", lab.repo)
	if got := strings.Contains(text, "noted: shop: TestPrice left red") || strings.Contains(text, "noted: example.test/shop::TestPrice left red"); got != want {
		lab.t.Errorf("%s: noted %t, want %t: %s", where, got, want, text)
	}
}

func (lab *contentLab) turn(session string) {
	lab.t.Helper()
	lab.session = session
	lab.start()
	lab.prompt("Go on with the shop.")
}

// red runs the tests as a host does that sends their output.
func (lab *contentLab) red() {
	lab.t.Helper()
	command := exec.Command("sh", "-c", goTest)
	command.Dir = lab.repo
	output, err := command.CombinedOutput()
	if err == nil {
		lab.t.Fatalf("expected a failure: %s", output)
	}
	lab.call++
	fields := map[string]any{"tool_name": "Bash", "tool_use_id": fmt.Sprint("red-", lab.call), "tool_input": map[string]any{"command": goTest}}
	lab.hook("claude-pre-tool-use", "PreToolUse", fields)
	fields["error"] = "Exit code 1\n" + string(output)
	lab.hook("claude-post-tool-use-failure", "PostToolUseFailure", fields)
}

const goTest = "go test ./..."

func TestANoteFollowsTheRedChange(t *testing.T) {
	t.Run("another edit of the same file on main, and a merge", func(t *testing.T) {
		lab := noteLab(t, true)
		lab.noted(true, "feature")
		lab.sh("git checkout -q base")
		lab.write("shop.go", shopWith("2", "5"))
		lab.sh("git commit -qam other")
		lab.noted(false, "base")
		lab.turn("on-base")
		lab.exec2(goTest)
		lab.sh("git checkout -q feature")
		lab.noted(true, "feature after a green run on base")
		lab.sh("git merge -q -X ours -m merge base")
		lab.noted(true, "the merge")
	})
	t.Run("a repair that is thrown away, and one that is committed", func(t *testing.T) {
		lab := noteLab(t, true)
		lab.turn("second")
		lab.edit("shop.go", shopWith("1 + 1", "0"))
		lab.exec2(goTest)
		lab.noted(false, "repaired")
		lab.sh("git checkout -q .")
		lab.noted(true, "thrown away")
		lab.edit("shop.go", shopWith("1 + 1", "0"))
		lab.write("README.md", "words\n")
		lab.sh("git add README.md shop.go && git commit -qm repair")
		lab.noted(false, "committed with a text file")
		lab.write("more.go", "package shop\n")
		lab.sh("git add more.go && git commit -qm more")
		lab.noted(false, "more work on top")
		lab.sh("git checkout -qb without HEAD~2")
		lab.noted(true, "a branch without the repair")
	})
	t.Run("squashed", func(t *testing.T) {
		lab := noteLab(t, true)
		lab.sh("git checkout -q base")
		lab.noted(false, "base")
		lab.sh("git merge -q --squash feature && git commit -qm squashed")
		lab.noted(true, "squashed")
	})
	t.Run("amended, rebased and stashed", func(t *testing.T) {
		lab := noteLab(t, false)
		lab.sh("git stash -q")
		lab.noted(false, "stashed")
		lab.sh("git stash pop -q")
		lab.noted(true, "back from the stash")
		lab.sh("git commit -qam red && git commit -q --amend -m again")
		lab.noted(true, "amended")
		lab.sh("git checkout -q base")
		lab.write("more.go", "package shop\n")
		lab.sh("git add more.go && git commit -qm more && git checkout -q feature && git rebase -q base")
		lab.noted(true, "rebased")
	})
	t.Run("never committed", func(t *testing.T) {
		lab := noteLab(t, false)
		lab.noted(true, "left")
		lab.write("shop.go", shopWith("3", "0"))
		lab.noted(true, "edited further")
		lab.sh("git checkout -q .")
		lab.noted(false, "discarded")
	})
	t.Run("a later turn edits and commits without a test", func(t *testing.T) {
		for name, script := range map[string]string{"same branch": "git commit -qam more", "new branch": "git checkout -qb later && git commit -qam more"} {
			lab := noteLab(t, false)
			lab.turn("second")
			lab.edit("shop.go", shopWith("1", "7"))
			lab.sh(script)
			lab.leave()
			lab.noted(true, name)
			lab.sh("git checkout -q base")
			lab.noted(false, "base")
		}
	})
	t.Run("a turn that goes to another commit", func(t *testing.T) {
		lab := noteLab(t, true)
		lab.sh("git checkout -q base")
		lab.write("shop.go", shopWith("2", "5"))
		lab.sh("git commit -qam other && git checkout -q feature")
		lab.turn("second")
		lab.sh("git checkout -q base")
		lab.endWith("claude", "I looked at the other branch.")
		lab.noted(false, "base")
		lab.sh("git checkout -q feature")
		lab.noted(true, "feature")
	})
	t.Run("a repair in a file that the rule does not cover", func(t *testing.T) {
		lab := newContentLabWithPolicy(t, shopRule)
		lab.write("go.mod", "module example.test/shop\n\ngo 1.27\n")
		lab.write("shop.go", shopWith("2", "0"))
		lab.write("rate.txt", "2")
		lab.write("shop_test.go", "package shop\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestPrice(t *testing.T) {\n\tb, _ := os.ReadFile(\"rate.txt\")\n\tif fmt.Sprint(Price()) != string(b) {\n\t\tt.Fatal(\"wrong price\")\n\t}\n}\n")
		lab.sh("git add . && git commit -qm setup")
		lab.turn("first")
		lab.edit("shop.go", shopWith("1", "0"))
		lab.sh("git commit -qam red")
		lab.red()
		lab.leave()
		lab.noted(true, "red")
		lab.turn("second")
		lab.edit("rate.txt", "1")
		lab.exec2(goTest)
		lab.noted(false, "repaired")
		lab.sh("git checkout -q .")
		lab.noted(true, "thrown away")
		lab.edit("rate.txt", "1")
		lab.sh("git commit -qam repair")
		lab.noted(false, "committed")
		lab.sh("git checkout -qb without HEAD~1")
		lab.noted(true, "a branch without the repair")
	})
}

func (lab *contentLab) exec2(command string) {
	lab.t.Helper()
	if out, diag, code := runWithStdin(lab.t, "", "exec", lab.repo, "--shell", "--", command); code != 0 {
		lab.t.Fatalf("%s: %d %s %s", command, code, out, diag)
	}
}

func TestWhatANoteSaysAndWhereItEnds(t *testing.T) {
	lab := noteLab(t, true)
	lab.session = "second"
	for _, host := range []string{"claude", "codex"} {
		out, _, _ := lab.hook(host+"-session-start", "SessionStart", map[string]any{"source": "startup"})
		if !strings.Contains(out, "TestPrice left red on ") || !strings.Contains(out, "not checked") {
			t.Errorf("%s: %s", host, out)
		}
	}
	// It is no proof: a session without a change is done, and the note only stands beside it.
	if text := lab.run(0, "done", lab.repo); !strings.HasPrefix(text, "done") || !strings.Contains(text, "noted: ") {
		t.Errorf("done: %s", text)
	}
	if text := lab.run(0, "status", lab.repo, "--json"); !strings.Contains(text, `"open_tests"`) {
		t.Error(text)
	}
	// Another worktree of the repository sees it, and a clone does not.
	other := filepath.Join(t.TempDir(), "other")
	lab.sh("git worktree add -q -b linked " + other)
	if text := lab.run(0, "status", other); !strings.Contains(text, "TestPrice left red") {
		t.Errorf("worktree: %s", text)
	}
	clone := filepath.Join(t.TempDir(), "clone")
	lab.sh("git clone -q . " + clone)
	if text := lab.run(0, "status", clone); strings.Contains(text, "noted:") {
		t.Errorf("clone: %s", text)
	}
	// A renamed test is named once.
	lab.write("shop_test.go", strings.ReplaceAll(priceTest, "TestPrice", "TestCost"))
	if text := lab.run(0, "status", lab.repo); !strings.Contains(text, "no file names it any more") {
		t.Errorf("renamed: %s", text)
	}
	if text := lab.run(0, "status", lab.repo); strings.Contains(text, "noted:") {
		t.Errorf("a second time: %s", text)
	}
}

func TestAnAcceptedReasonLeavesANote(t *testing.T) {
	lab := handoffLab(t, shopRule, oldTest, otherShop)
	if text := lab.endWith("claude", olderMessage); !strings.Contains(text, "open, not done") {
		t.Fatal(text)
	}
	lab.sh("git commit -qam work")
	lab.turn("later")
	text := lab.run(0, "status", lab.repo)
	if !strings.Contains(text, "TestOld left open after a check on ") || strings.Contains(text, "left red") {
		t.Errorf("%s", text)
	}
	lab.edit("shop_test.go", "package shop\nimport \"testing\"\nfunc TestOld(t *testing.T){}\n")
	lab.exec2(goTest)
	if text = lab.run(0, "status", lab.repo); strings.Contains(text, "noted:") {
		t.Errorf("repaired: %s", text)
	}
}
