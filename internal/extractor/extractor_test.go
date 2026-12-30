package extractor

import (
	"slices"
	"strings"
	"testing"
)

func TestExtractEmpty(t *testing.T) {
	if got := Extract(""); len(got) != 0 {
		t.Errorf("expected no suggestions for empty input, got %+v", got)
	}
}

func TestExtractReadOnlyPattern(t *testing.T) {
	prose := "Don't edit generated/**. It's build output."
	got := Extract(prose)
	if len(got) == 0 {
		t.Fatal("expected at least one suggestion from 'don't edit' prose")
	}
	found := false
	for _, s := range got {
		if s.Kind == "deny_write" {
			for _, p := range s.Paths {
				if p == "generated/**" {
					found = true
				}
			}
		}
	}
	if !found {
		t.Errorf("expected deny_write for generated/**, got: %+v", got)
	}
}

// The suggestion has to be a rule that compiles and protects what the sentence names.
func TestExtractNamesEveryPathAsAPattern(t *testing.T) {
	for prose, want := range map[string][]string{
		"Do not edit `vendor/`.":                                   {"vendor/**"},
		"Do not touch `vendor/` or `third_party/`.":                {"vendor/**", "third_party/**"},
		"Don't edit files in `generated/`.":                        {"generated/**"},
		"Never edit vendor/.":                                      {"vendor/**"},
		"Never modify `go.sum`.":                                   {"go.sum"},
		"`schema.sql` is read-only.":                               {"schema.sql"},
		"`docs/api.md` is generated.":                              {"docs/api.md"},
		"docs/api.md is auto-generated from the code.":             {"docs/api.md"},
		"Never edit src/gen.go, src/gen_test.go. See docs/gen.md.": {"src/gen.go", "src/gen_test.go"},
		"Do not modify the tests to make them pass.":               nil,
		"Never touch Node.js internals, e.g. the loader.":          nil,
		"Never edit files outside of Makefile.":                    {"Makefile"},
		"Don't edit this.":                                         nil,
	} {
		var got []string
		for _, suggestion := range Extract(prose) {
			if suggestion.Kind == "deny_write" {
				got = append(got, suggestion.Paths...)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q names %q, want %q", prose, got, want)
		}
	}
}

func TestExtractSecretsPattern(t *testing.T) {
	prose := "Never commit .env files."
	got := Extract(prose)
	found := false
	for _, s := range got {
		if s.ID == "extract-no-secrets" && s.Mode == "block" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected extract-no-secrets (block mode), got: %+v", got)
	}
}

func TestExtractRunBeforeCommitPattern(t *testing.T) {
	prose := "Run `go test ./...` before committing."
	got := Extract(prose)
	found := false
	for _, s := range got {
		if s.Kind == "require_command" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected require_command, got: %+v", got)
	}
}

func TestExtractCIGreenPattern(t *testing.T) {
	prose := "CI must be green before merging."
	got := Extract(prose)
	found := false
	for _, s := range got {
		if s.Kind == "require_claim" && len(s.Claims) > 0 && s.Claims[0] == "ci-green" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected ci-green require_claim, got: %+v", got)
	}
}

func TestExtractDedupes(t *testing.T) {
	prose := "Don't edit generated/**.\nDon't edit generated/**.\n"
	got := Extract(prose)
	count := 0
	for _, s := range got {
		if strings.HasPrefix(s.ID, "extract-read-only-") {
			count++
		}
	}
	if count > 1 {
		t.Errorf("expected deduplication; got %d read-only entries", count)
	}
}

func TestExtractRejectsNonPaths(t *testing.T) {
	// "don't edit this" is too vague to produce a rule.
	got := Extract("Don't edit this.")
	for _, s := range got {
		if s.Kind == "deny_write" {
			t.Errorf("should not infer rule from 'don't edit this': %+v", s)
		}
	}
}

func TestExtractCitesLine(t *testing.T) {
	prose := "line 1\nDon't edit src/main.go.\nline 3"
	got := Extract(prose)
	for _, s := range got {
		if s.Kind == "deny_write" && len(s.Evidence) > 0 {
			if !strings.Contains(s.Evidence[0], "line 2") {
				t.Errorf("expected citation to line 2, got: %s", s.Evidence[0])
			}
		}
	}
}

func TestSlugify(t *testing.T) {
	cases := map[string]string{
		"generated/**":   "generated",
		".env":           "env",
		"src/main.go":    "src-main-go",
		"Cmd with space": "cmd-with-space",
		"":               "rule",
	}
	for in, want := range cases {
		if got := slugify(in); got != want {
			t.Errorf("slugify(%q): got %q want %q", in, got, want)
		}
	}
}

func TestIsPlausiblePath(t *testing.T) {
	good := []string{"generated/**", ".env", "src/main.go", "docs/**", "*.md", "Makefile"}
	bad := []string{"this", "anything", "the code", "them"}
	for _, g := range good {
		if !isPlausiblePath(g) {
			t.Errorf("%q should be plausible", g)
		}
	}
	for _, b := range bad {
		if isPlausiblePath(b) {
			t.Errorf("%q should NOT be plausible", b)
		}
	}
}

func TestExtractUsesCollisionResistantSemanticIDs(t *testing.T) {
	t.Parallel()
	prose := strings.Join([]string{
		"Don't edit src/foo-bar.go.",
		"Don't edit src/foo_bar.go.",
		"Don't edit src/" + strings.Repeat("a", 55) + "-one.txt.",
		"Don't edit src/" + strings.Repeat("a", 55) + "-two.txt.",
	}, "\n")
	got := Extract(prose)
	if len(got) != 4 {
		t.Fatalf("collision candidates collapsed: %#v", got)
	}
	ids := map[string]struct{}{}
	for _, suggestion := range got {
		if len(suggestion.ID) > maxSuggestionIDBytes || !strings.HasPrefix(suggestion.ID, "extract-read-only-") {
			t.Fatalf("invalid bounded readable id %q", suggestion.ID)
		}
		if _, exists := ids[suggestion.ID]; exists {
			t.Fatalf("duplicate generated id %q", suggestion.ID)
		}
		ids[suggestion.ID] = struct{}{}
	}
}

func TestExtractMergesTrueDuplicateProvenance(t *testing.T) {
	t.Parallel()
	got := Extract("Don't edit src/main.go.\nDon't edit src/main.go.\n")
	if len(got) != 1 || len(got[0].Evidence) != 2 {
		t.Fatalf("duplicate provenance = %#v", got)
	}
}

func TestExtractSupportsCanonicalBareFilenamesOnly(t *testing.T) {
	t.Parallel()
	if !isPlausiblePath("Makefile") || !isPlausiblePath("Dockerfile") {
		t.Fatal("canonical bare filename was rejected")
	}
	if isPlausiblePath("output") || isPlausiblePath("artifact") {
		t.Fatal("arbitrary noun was accepted as a path")
	}
	got := Extract("Don't edit Makefile.\nDon't edit output.")
	if len(got) != 1 || got[0].Paths[0] != "Makefile" {
		t.Fatalf("bare filename extraction = %#v", got)
	}
}

func TestExtractLongUnicodeIDsAreDeterministic(t *testing.T) {
	t.Parallel()
	content := "Don't edit docs/Überprüfung-" + strings.Repeat("秘密", 80) + ".md."
	first, second := Extract(content), Extract(content)
	if len(first) != 1 || len(second) != 1 || first[0].ID != second[0].ID {
		t.Fatalf("unicode extraction is not deterministic: %#v vs %#v", first, second)
	}
	if len(first[0].ID) > maxSuggestionIDBytes || !strings.HasPrefix(first[0].ID, "extract-read-only-") {
		t.Fatalf("unicode id is not bounded/readable: %q", first[0].ID)
	}
}

func TestSuggestionIdentityNormalizesCommands(t *testing.T) {
	t.Parallel()
	a := Extract("Run `go   test ./...` before committing.")
	b := Extract("Run `go test ./...` before committing.")
	if len(a) != 1 || len(b) != 1 || a[0].ID != b[0].ID {
		t.Fatalf("command whitespace changed semantic identity: %#v vs %#v", a, b)
	}
}

func TestQuoteLineDiagnosticIndices(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		index int
		want  string
	}{
		{name: "negative", index: -2, want: "line -1: value"},
		{name: "zero", index: -1, want: "line 0: value"},
		{name: "first", index: 0, want: "line 1: value"},
		{name: "one to two digits", index: 9, want: "line 10: value"},
		{name: "two to three digits", index: 99, want: "line 100: value"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := quoteLine(test.index, "value"); got != test.want {
				t.Fatalf("quoteLine(%d) = %q, want %q", test.index, got, test.want)
			}
		})
	}
}
