package ingest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIncludesThatAddNoRulesAreReported(t *testing.T) {
	for name, test := range map[string]struct {
		include string
		missing string
		warning string
	}{
		"missing file":     {include: "rules/none.yml", missing: "rules/none.yml"},
		"empty pattern":    {include: "rules/x*.yml", warning: "matches no file"},
		"recursive glob":   {include: "rules/**/*.yml", warning: "matches one directory"},
		"existing file":    {include: "rules/a.yml"},
		"existing pattern": {include: "rules/*.yml"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("RECONC_HOME", t.TempDir())
			repo := t.TempDir()
			for path, content := range map[string]string{".reconc.yml": "include: ['" + test.include + "']\n", "rules/a.yml": "rules: []\n", "rules/sub/b.yml": "rules: []\n"} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, path)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(repo, path), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			bundle, err := LoadPolicySources(repo)
			if err != nil {
				t.Fatal(err)
			}
			if missing := strings.Join(bundle.MissingIncludes(), " "); missing != test.missing {
				t.Fatalf("missing includes = %q, want %q", missing, test.missing)
			}
			reported := strings.Join(bundle.Discovery.Warnings, "\n")
			if strings.Contains(reported, "include") != (test.warning != "") || !strings.Contains(reported, test.warning) {
				t.Fatalf("warnings = %q, want %q", reported, test.warning)
			}
		})
	}
}
