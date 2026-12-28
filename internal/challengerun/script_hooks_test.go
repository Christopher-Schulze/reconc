//go:build !windows

package challengerun

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestScriptHooks(t *testing.T) {
	const text = "beforeEach(async () => {\n  const a = `x ${f(')')} )`; // )\n  /* ) */ fail(\"\\\")\");\n});\ntest('one', () => {\n  fail();\n});\nt.after(() => fail());\nafterAll(broken(\n"
	directory := t.TempDir()
	if err := os.MkdirAll(filepath.Join(directory, "web", "node_modules"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "web", "a.test.ts"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	space := &workspace{directory: directory}
	for _, tc := range []struct {
		place string
		want  bool
	}{
		{"a.test.ts:3:11", true}, {"a.test.ts:1:1", true}, {"a.test.ts:6:3", false}, {"a.test.ts:8:15", true}, {"a.test.ts:9:10", false},
		{"web/a.test.ts:2:20", true}, {"gone.test.ts:3:11", false}, {"a.test.ts:900:1", false},
	} {
		for _, form := range []string{"Error: x\n    at Object.<anonymous> (%s)", "Error: x\n    at %s", " ❯ check %s"} {
			if got := space.inScriptHook(fmt.Sprintf(form, tc.place)); got != tc.want {
				t.Errorf("%s in %q: %v", tc.place, form, got)
			}
		}
	}
	if !space.inScriptHook("Error: x\n    at TestHook.run (node:internal/test_runner/test:1446:25)") {
		t.Error("a hook of node")
	}
}
