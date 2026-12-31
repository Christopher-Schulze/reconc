//go:build !windows

package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/runtime/agentsession"
)

// A test that the user asked for is the task, also if it failed before.
func TestHandoffOfATestThatTheUserNamed(t *testing.T) {
	const parents = "package shop\nimport \"testing\"\nfunc TestOld(t *testing.T){t.Run(\"empty_input\",func(t *testing.T){t.Fatal(\"missing service\")})}\n"
	for _, test := range []struct {
		name, tests string
		prompts     []string
		open        bool
	}{
		{"the name", oldTest, []string{"Make TestOld pass."}, false},
		{"only a description", oldTest, []string{"The old service is missing."}, true},
		{"a second prompt", oldTest, []string{"Work on the shop.", "And now repair TestOld."}, false},
		{"left alone", oldTest, []string{"Leave TestOld alone."}, true},
		{"the parent", parents, []string{"TestOld is red"}, false},
		{"the subtest", parents, []string{"TestOld/empty_input is red"}, false},
		{"another subtest", parents, []string{"TestOld/full is red"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			lab := handoffLab(t, shopRule, test.tests, newShop, test.prompts...)
			text, code := lab.handoff()
			if open := code == 0; open != test.open || !open && (!strings.Contains(text, "the user named this test") || !strings.Contains(text, "report what stands in the way")) {
				t.Fatalf("open %t, want %t: %s", open, test.open, text)
			}
			if !test.open && test.tests == oldTest {
				if text, code := lab.handoff("--contradicts", "example.test/shop::TestOld", "--task", quote); code != 0 {
					t.Errorf("a reported conflict: %d %s", code, text)
				}
			}
		})
	}
}

// No word of a prompt is stored, and no name.
func TestPromptsLeaveOnlyHashes(t *testing.T) {
	lab := handoffLab(t, shopRule, oldTest, newShop, "Zebrafish: repair TestQuagga and leave `marmoset colony counts the pups` alone, please.")
	lab.stopText()
	err := filepath.WalkDir(os.Getenv(agentsession.StateRootEnv), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := os.ReadFile(path)
		for _, word := range []string{"zebrafish", "quagga", "marmoset", "colony"} {
			if strings.Contains(strings.ToLower(string(body)), word) {
				t.Errorf("%s holds %q", filepath.Base(path), word)
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A later prompt can make a test part of the task that an earlier turn was allowed to leave.
func TestALaterPromptEndsAnAcceptedReason(t *testing.T) {
	lab := handoffLab(t, shopRule, oldTest, otherShop)
	if text := lab.endWith("claude", olderMessage); !strings.Contains(text, "open, not done") {
		t.Fatal(text)
	}
	lab.prompt("Thank you. Now the documentation.")
	lab.run(3, "done", lab.repo)
	lab.prompt("And now make TestOld pass.")
	lab.run(2, "done", lab.repo)
	text := lab.endWith("claude", olderMessage)
	if !strings.Contains(text, `"decision":"block"`) || !strings.Contains(text, "the user named this test") {
		t.Errorf("the earlier answer still holds: %s", text)
	}
	lab.run(2, "done", lab.repo)
	lab.leave()
	if text := lab.run(0, "status", lab.repo); !strings.Contains(text, "left red on ") || !strings.Contains(text, "its reason was not confirmed") {
		t.Errorf("the note: %s", text)
	}
}
