package runtime

import "testing"

func TestVariablesCaptureOneNonEmptyNamePart(t *testing.T) {
	for _, test := range []struct {
		pattern, path, captured string
		matched                 bool
	}{
		{"docs/TASK-{id}.md", "docs/TASK-.md", "", false},
		{"docs/TASK-{id}.md", "docs/TASK-7.md", "7", true},
		{"src/{id}/**", "src/api/a\nb.go", "api", true},
		{"docs/{id}", "docs/note ", "note ", true},
	} {
		captures, matched, err := MatchTemplate(test.pattern, test.path)
		if err != nil || matched != test.matched || captures["id"] != test.captured {
			t.Errorf("%q on %q = %v, %v, %v", test.pattern, test.path, captures, matched, err)
		}
	}
}
