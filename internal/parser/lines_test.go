package parser

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/ingest"
)

// Every error names the line of the file, also below a fence and behind blank lines.
func TestErrorsNameTheLineOfTheFile(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	rule := func(id, kind, path string) string {
		return "  - id: " + id + "\n    kind: " + kind + "\n    paths: [" + path + "]\n    message: m\n"
	}
	for _, test := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"blank lines", map[string]string{"policies/a.yml": "\n\n\nrules:\n" + rule("a", "deny_writ", "x")}, "policies/a.yml:5: unknown rule kind"},
		{"a comment", map[string]string{"policies/a.yml": "# text\n\nrules:\n" + rule("a", "deny_writ", "x")}, "policies/a.yml:4: unknown rule kind"},
		{"a syntax error", map[string]string{"policies/a.yml": "\n\nrules:\n" + rule("a", "deny_write", "*.pem")}, "yaml: line 6:"},
		{"a block", map[string]string{"AGENTS.md": "# A\n\n```reconc\nrules:\n" + rule("a", "deny_writ", "x") + "```\n"}, "AGENTS.md:5: unknown rule kind"},
		{"a block with blank lines", map[string]string{"AGENTS.md": "# A\n\n```reconc\n\n \nrules:\n" + rule("a", "deny_writ", "x") + "```\n"}, "AGENTS.md:7: unknown rule kind"},
		{"a syntax error in a block", map[string]string{"AGENTS.md": "# A\n\n```reconc\nrules:\n" + rule("a", "deny_write", "*.pem") + "```\n"}, "yaml: line 7:"},
		{"a block with CRLF", map[string]string{"AGENTS.md": strings.ReplaceAll("# A\n\n```reconc\n\nrules:\n"+rule("a", "deny_writ", "x")+"```\n", "\n", "\r\n")}, "AGENTS.md:6: unknown rule kind"},
		{"twice in one file", map[string]string{"policies/a.yml": "rules:\n" + rule("a", "deny_write", "x") + rule("b", "deny_write", "y") + rule("a", "deny_write", "z")}, "first defined in policies/a.yml:2, redefined in policies/a.yml:10"},
		{"in two files", map[string]string{"policies/a.yml": "rules:\n" + rule("a", "deny_write", "x"), "policies/b.yml": "\nrules:\n" + rule("a", "deny_write", "x")}, "first defined in policies/a.yml:2, redefined in policies/b.yml:3"},
		{"in a scope", map[string]string{"policies/a.yml": "rules:\n" + rule("a", "deny_write", "x") + "scopes:\n  - paths: ['s/**']\n    rules:\n    - {id: a, kind: deny_write, paths: [y], message: m}\n"}, "first defined in policies/a.yml:2, redefined in scope of policies/a.yml:9"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			if test.files["AGENTS.md"] == "" {
				test.files["AGENTS.md"] = "# A\n"
			}
			for name, text := range test.files {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			bundle, err := ingest.LoadPolicySources(root)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = ParseRuleDocuments(bundle); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("error = %v, want %q", err, test.want)
			}
		})
	}
}
