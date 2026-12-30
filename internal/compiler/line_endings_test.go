package compiler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/ingest"
)

// Git for Windows checks text out with CRLF. The policy and its lock stay the same.
func TestACheckoutWithOtherLineEndingsHasTheSameLock(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	compile := func(newline string) string {
		root := t.TempDir()
		for name, text := range map[string]string{
			".reconc.yml": "default_mode: block\nrules:\n  - id: generated\n    kind: deny_write\n    paths: ['gen/**']\n    message: |\n      Do not edit.\n      Run the generator.\n",
			"AGENTS.md":   "# Agents\n\n```reconc\nrules:\n  - id: inline\n    kind: forbid_command\n    commands: ['git push']\n    command_match: prefix\n    message: ask first\n```\n",
		} {
			if err := os.WriteFile(filepath.Join(root, name), []byte(strings.ReplaceAll(text, "\n", newline)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		bundle, err := ingest.LoadPolicySources(root)
		if err != nil {
			t.Fatal(err)
		}
		_, body, err := renderPolicyBundle(bundle, "test")
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	if unix, windows := compile("\n"), compile("\r\n"); unix != windows {
		t.Errorf("the lock depends on the line endings:\n%s\n%s", unix, windows)
	}
}
