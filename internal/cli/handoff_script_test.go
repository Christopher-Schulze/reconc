//go:build !windows

package cli

import (
	"os/exec"
	"strings"
	"testing"
)

func TestHandoffForScriptRunner(t *testing.T) {
	if _, err := exec.LookPath("bun"); err != nil {
		t.Skip(err)
	}
	policy := strings.NewReplacer("*.go", "*.js", "go test ./...", "bun test").Replace(shopRule)
	const old = "import { test, expect } from 'bun:test';\ntest('old', () => { expect(1).toBe(2); });\n"
	for _, tc := range []struct{ name, tests, want string }{
		{"untouched", "", ""},
		{"changed test", strings.Replace(old, "toBe(2)", "toBe( 2 )", 1), "failing test changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lab := newContentLabWithPolicy(t, policy)
			lab.write("package.json", "{}\n")
			lab.write("shop.js", "export const price = () => 1;\n")
			lab.write("a.test.js", old)
			lab.sh("git add . && git commit -qm setup")
			lab.session = "shop"
			lab.start()
			lab.edit("shop.js", "export const price = () => 2;\n")
			if tc.tests != "" {
				lab.edit("a.test.js", tc.tests)
			}
			lab.fail("bun test")
			if text := lab.run(2, "next", lab.repo); !strings.Contains(text, "reconc handoff") {
				t.Fatal(text)
			}
			text, code := lab.handoff()
			if (code == 0) != (tc.want == "") || !strings.Contains(text, tc.want) {
				t.Fatalf("%d %s", code, text)
			}
		})
	}
}
