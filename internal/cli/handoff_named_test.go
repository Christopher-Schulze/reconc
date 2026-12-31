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
