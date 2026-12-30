package compiler

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/policy"
)

func TestMisleadingPathsAreReported(t *testing.T) {
	root := t.TempDir()
	for _, directory := range []string{"vendor", "app/[id]", "tools"} {
		if err := os.MkdirAll(filepath.Join(root, directory), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, mode := range map[string]os.FileMode{"tools/ok.sh": 0o755, "tools/plain.sh": 0o644, "file": 0o644} {
		if err := os.WriteFile(filepath.Join(root, name), nil, mode); err != nil {
			t.Fatal(err)
		}
	}
	for pattern, want := range map[string]string{
		"vendor": `write "vendor/**"`, "file": "", "new": "", "vendor/**": "", "**": "", "src/**/*.go": "",
		"app/[slug]/page.tsx": `write \[slug\]`, "app/[id]/page.tsx": `write \[id\]`, "other/[id]/x": "", "app/[...all]/x": `write \[...all\]`, "app/[[...all]]/x": `write \[\[...all\]\]`,
		"a/[a-c]/b": "", "a/[a-zA-Z_]/b": "", "a/[abc]/b": "", `app/\[slug\]/x`: "", "a/[post-id]/b": `write \[post-id\]`,
		"src/**.go": `write "src/**/*.go"`, "**.md": `write "**/*.md"`, "foo**": "stays in one directory", "a*/b": "",
	} {
		warnings := strings.Join(misleadingPathWarnings(root, []policy.Rule{{ID: "r", Kind: policy.KindDenyWrite, Paths: []string{pattern}}}), "\n")
		if want == "" && warnings != "" || !strings.Contains(warnings, want) {
			t.Errorf("%s: %q, want %q", pattern, warnings, want)
		}
	}
	for script, want := range map[string]string{
		"tools/ok.sh": "", "tools/gone.sh": "does not exist", "tools/ok.sh --strict": "put the words behind the name into args", "tools": "is no file", "tools/{name}.sh": "", "tools/plain.sh": "is not executable",
	} {
		if script == "tools/plain.sh" && runtime.GOOS == "windows" {
			continue
		}
		for _, rule := range []policy.Rule{{ID: "r", Kind: policy.KindRequireScript, Script: script}, {ID: "r", Kind: policy.KindAllOf, Checks: []policy.Check{{Kind: policy.KindRequireScript, Script: script}}}} {
			warnings := strings.Join(misleadingPathWarnings(root, []policy.Rule{rule}), "\n")
			if want == "" && warnings != "" || !strings.Contains(warnings, want) {
				t.Errorf("%s: %q, want %q", script, warnings, want)
			}
		}
	}
}
