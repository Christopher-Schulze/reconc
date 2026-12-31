//go:build !windows

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The reasons "flaky" and "could not run" at the end of a turn.
func TestAFlakyTestAtTheEndOfATurn(t *testing.T) {
	for _, test := range []struct {
		name, before, now, says string
		open                    bool
	}{
		{"flaky before too", "FP", "FFP", "TestSometimes: flaky before too: failed in 4 of 8 runs before and in ", true},
		{"flaky since the change", "P", "FFP", "stable before, unstable since your change", false},
		{"no pass", "P", "F", "no pass in 8 runs", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			for state, pattern := range map[string]string{"0": test.before, "1": test.now} {
				if err := os.WriteFile(filepath.Join(directory, state), []byte(pattern), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			body := fmt.Sprintf("package shop\nimport (\"os\";\"strings\";\"testing\")\nfunc TestSometimes(t *testing.T){\ncode, _ := os.ReadFile(\"shop.go\")\nstate := %q + \"/0\"\nif strings.Contains(string(code), \"return 1\") {state = %q + \"/1\"}\npattern, _ := os.ReadFile(state)\ncount, _ := os.ReadFile(state + \"-count\")\n_ = os.WriteFile(state + \"-count\", append(count, '.'), 0o600)\nif pattern[len(count)%%len(pattern)] == 'F' {t.Fatal(\"lost\")}\n}\n", directory, directory)
			lab := handoffLab(t, shopRule, body, "package shop\nfunc Price() int {return 2}\nfunc Other() int {return 1}\n")
			text := lab.endWith("claude", "The shop is ready. TestSometimes fails, but it is flaky.")
			if open := !strings.Contains(text, `"decision":"block"`); open != test.open || !strings.Contains(text, test.says) {
				t.Fatalf("open %t, want %t and %q:\n%s", open, test.open, test.says, text)
			}
			if test.open {
				lab.run(3, "done", lab.repo)
				if text := lab.run(0, "status", lab.repo); !strings.Contains(text, "open: example.test/shop::TestSometimes: flaky before too") || strings.Contains(text, "noted:") {
					t.Errorf("status: %s", text)
				}
			}
		})
	}
}

func TestTestsThatCouldNotRun(t *testing.T) {
	const message = "The shop is ready. I could not run the tests here."
	for _, test := range []struct{ name, tests, shop, says string }{
		{"they stop", priceTest, "package shop\nfunc Price() int {return missing}\nfunc Other() int {return 0}\n", "stops before the first test: ./shop.go:2:26: undefined: missing"},
		{"they run and fail", priceTest, brokenShop, "no run of it is recorded for this content. example.test/shop::TestPrice fails"},
		{"they run and pass", priceTest, otherShop, "The tests pass. Run it once yourself"},
	} {
		t.Run(test.name, func(t *testing.T) {
			lab := unrunLab(t, test.tests, test.shop)
			text := lab.endWith("claude", message)
			if !strings.Contains(text, `"decision":"block"`) || !strings.Contains(text, test.says) || !strings.Contains(text, "Reconc ran the tests.") {
				t.Errorf("want %q:\n%s", test.says, text)
			}
			lab.run(2, "done", lab.repo)
		})
	}
}
