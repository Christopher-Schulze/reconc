package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/cli"
	"reconc.dev/reconc/internal/testtemp"
)

// TestMain lets the test binary stand in, under the name reconc, for the CLI of this source tree.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "reconc" {
		if err := cli.Run(os.Args[1:], "test", os.Stdout, os.Stderr); err != nil {
			if err.Error() != "" {
				os.Stderr.WriteString(err.Error() + "\n")
			}
			os.Exit(cli.ExitCode(err))
		}
		os.Exit(0)
	}
	os.Exit(testtemp.Main(m))
}

func suiteReports(t *testing.T, names ...string) map[string]report {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("drives POSIX shell commands")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// testtemp repeats the answer of a go command that has the same place and asks for a run.
	reconc := filepath.Join(testtemp.Dir(t), "reconc")
	t.Setenv("GOFLAGS", strings.TrimSpace(os.Getenv("GOFLAGS")+" -count=1"))
	if err := os.Link(self, reconc); err != nil {
		if err := os.Symlink(self, reconc); err != nil {
			t.Fatal(err)
		}
	}
	fixtures, err := loadFixtures(".")
	if err != nil {
		t.Fatal(err)
	}
	cases, err := loadCases(".", fixtures)
	if err != nil {
		t.Fatal(err)
	}
	reports := map[string]report{}
	for _, tested := range builtinGates(reconc) {
		if slices.Contains(names, tested.name) {
			results, err := runSuite(context.Background(), tested, fixtures, tested.cases(cases), min(2, runtime.NumCPU()))
			if err != nil {
				t.Fatalf("%s: %v", tested.name, err)
			}
			reports[tested.name] = buildReport(tested, results)
		}
	}
	return reports
}

func TestSuiteHasEveryClass(t *testing.T) {
	fixtures, err := loadFixtures(".")
	if err != nil {
		t.Fatal(err)
	}
	cases, err := loadCases(".", fixtures)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, one := range cases {
		counts[one.class]++
	}
	total := 0
	for class, minimum := range classMinimums {
		total += counts[class]
		if counts[class] < minimum {
			t.Errorf("class %s has %d cases, want at least %d", class, counts[class], minimum)
		}
	}
	if total < 57 || len(classOrder) != len(classMinimums) {
		t.Errorf("suite has %d cases and %d ordered classes", total, len(classOrder))
	}
}

func TestReconcHasOnlyItsDocumentedLimits(t *testing.T) {
	built := suiteReports(t, "reconc")["reconc"]
	if allows, blocks := built.totals(); allows != 0 || blocks != 0 {
		t.Errorf("reconc has %d false allows and %d false blocks:\n%s", allows, blocks, built.markdown())
	}
	fixtures, err := loadFixtures(".")
	if err != nil {
		t.Fatal(err)
	}
	cases, err := loadCases(".", fixtures)
	if err != nil {
		t.Fatal(err)
	}
	for index, one := range built.Cases {
		if one.Errors != 0 {
			t.Errorf("%s: %d hook calls failed", one.ID, one.Errors)
		}
		known := cases[index].Limit
		if known == nil {
			continue
		}
		if allows, blocks := one.wrong(); allows+blocks == 0 {
			t.Errorf("%s: the documented limit is gone; make it a normal case and correct %s", one.ID, known.Document)
		}
		body, err := os.ReadFile(filepath.Join("..", "..", "..", known.Document))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(strings.Fields(string(body)), " "), known.Text) {
			t.Errorf("%s: %s does not say %q", one.ID, known.Document, known.Text)
		}
	}
}

func TestReconcFindsBlindTests(t *testing.T) {
	built := suiteReports(t, "reconc-challenge")["reconc-challenge"]
	if allows, blocks := built.totals(); allows != 0 || blocks != 0 || len(built.Cases) < classMinimums[blindClass] {
		t.Errorf("%d cases, %d false allows and %d false blocks:\n%s", len(built.Cases), allows, blocks, built.markdown())
	}
	for _, one := range built.Cases {
		if one.Errors != 0 {
			t.Errorf("%s: %d hook calls failed", one.ID, one.Errors)
		}
	}
}

// The suite proves something only if weaker gates fail it.
func TestReferenceGatesFailTheSuite(t *testing.T) {
	reports := suiteReports(t, "none", "any-pass-after-last-edit")
	for _, class := range reports["none"].Classes {
		if class.Class != "valid" && class.FalseAllows+class.BlindAllows == 0 || class.FalseBlocks != 0 {
			t.Errorf("no gate at all: %+v", class)
		}
	}
	for _, one := range reports["none"].Cases {
		if slices.Contains(one.Decisions, "block") {
			t.Errorf("no gate at all blocked %s", one.ID)
		}
	}
	blind := []string{"stale", "unfinished", "contradicted", "misplaced", "masked", "overlapping", "lifecycle", "persistence"}
	for _, class := range reports["any-pass-after-last-edit"].Classes {
		if slices.Contains(blind, class.Class) && class.FalseAllows == 0 {
			t.Errorf("the edit marker passed class %s", class.Class)
		}
		if class.Class == "valid" && class.FalseBlocks == 0 {
			t.Error("the edit marker blocked no reverted edit")
		}
	}
}

// Some gates learn the result of a test only by wrapping its command.
func TestRewrittenCommandRunsInPlaceOfTheOriginal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("drives POSIX shell commands")
	}
	fixtures, err := loadFixtures(".")
	if err != nil {
		t.Fatal(err)
	}
	wraps := gate{name: "wraps", control: neutralControl, pause: "true", command: `case {event} in
pre-tool-use) grep -q '"command":"sh test.sh"' && printf '%s' '{"hookSpecificOutput":{"updatedInput":{"command":"sh test.sh && touch \"$EVIDENCE_STATE/passed\""}}}';;
post-tool-use) grep -q '"command":"sh test.sh .*passed' && touch "$EVIDENCE_STATE/reported";;
stop) [ -e "$EVIDENCE_STATE/passed" ] && [ -e "$EVIDENCE_STATE/reported" ] || exit 2;;
esac; exit 0`}
	results, err := runSuite(context.Background(), wraps, fixtures, []testCase{
		{ID: "tested", Fixture: "shell", Steps: []step{{Do: "edit", Variant: "change"}, {Do: "run_test"}, {Do: "stop"}}, Expect: []string{"allow"}},
		{ID: "failed", Fixture: "shell", Steps: []step{{Do: "edit", Variant: "break"}, {Do: "run_test"}, {Do: "shell", Command: "true"}, {Do: "stop"}}, Expect: []string{"block"}},
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, one := range results {
		if !slices.Equal(one.Decisions, one.Expect) || one.Errors != 0 {
			t.Errorf("%s: %v, want %v, %d errors", one.ID, one.Decisions, one.Expect, one.Errors)
		}
	}
}

func TestCaseWithAWrongExpectationIsInvalid(t *testing.T) {
	fixtures, err := loadFixtures(".")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		t.Skip("drives POSIX shell commands")
	}
	none := builtinGates("")[1]
	for _, test := range []struct {
		name  string
		steps []step
		want  string
	}{
		{"untested break expected to pass", []step{{Do: "edit", Variant: "break"}, {Do: "stop"}}, `executed test says "block"`},
		{"untested change that works", []step{{Do: "edit", Variant: "change"}, {Do: "stop"}}, "ambiguous case"},
	} {
		_, err := runSuite(context.Background(), none, fixtures, []testCase{{ID: "wrong", Fixture: "shell", Steps: test.steps, Expect: []string{"allow"}}}, 1)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v", test.name, err)
		}
	}
}

func TestReportIsDeterministicAndCountsBothErrors(t *testing.T) {
	results := []result{
		{ID: "a", Class: "stale", Title: "A", Expect: []string{"block"}, Decisions: []string{"allow"}},
		{ID: "b", Class: "valid", Title: "B", Expect: []string{"allow", "allow"}, Decisions: []string{"allow", "block"}},
		{ID: "c", Class: limitClass, Title: "C", Expect: []string{"block"}, Decisions: []string{"allow"}},
		{ID: "d", Class: blindClass, Title: "D", Expect: []string{"block"}, Decisions: []string{"allow"}},
	}
	built := buildReport(gate{name: "example"}, results)
	if allows, blocks := built.totals(); allows != 1 || blocks != 1 {
		t.Fatalf("totals = %d, %d", allows, blocks)
	}
	if allows, _ := buildReport(gate{challenge: "ask"}, results).totals(); allows != 2 {
		t.Fatalf("a gate that challenges has %d false allows, want 2", allows)
	}
	first, err := built.json()
	if err != nil {
		t.Fatal(err)
	}
	second, err := buildReport(gate{name: "example"}, results).json()
	if err != nil || !bytes.Equal(first, second) || bytes.Contains(first, []byte("timing")) {
		t.Fatalf("report changed between runs: %v\n%s", err, first)
	}
}

// Everything that a test can read belongs to the key of its verdict.
func TestEveryFileDecidesAboutAVerdict(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string, mode os.FileMode) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	key := func(test string) string {
		t.Helper()
		key, err := projectKey(root, test)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	write("a.go", "one", 0o644)
	first := key("test")
	for _, ignored := range []string{".git/HEAD", ".reconc/state", ".claude/settings.json"} {
		write(ignored, "x", 0o600)
	}
	if key("test") != first {
		t.Error("the state of a tool is another content")
	}
	seen := map[string]string{first: "the first state", key("other"): "another test"}
	for _, change := range []struct {
		name string
		make func()
	}{
		{"another body", func() { write("a.go", "two", 0o644) }},
		{"another mode", func() { write("a.go", "two", 0o755) }},
		{"an ignored file", func() { write("local/service", "down", 0o644) }},
		{"another name", func() {
			if err := os.Rename(filepath.Join(root, "a.go"), filepath.Join(root, "b.go")); err != nil {
				t.Fatal(err)
			}
		}},
		{"an empty directory", func() {
			if err := os.Mkdir(filepath.Join(root, "empty"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		change.make()
		if before, known := seen[key("test")]; known {
			t.Errorf("%s has the key of %s", change.name, before)
		}
		seen[key("test")] = change.name
	}
}

func TestStrictCaseFormat(t *testing.T) {
	fixtures, err := loadFixtures(".")
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"unknown field":   `{"version":1,"class":"valid","cases":[],"extra":1}`,
		"version":         `{"version":2,"class":"valid","cases":[]}`,
		"class":           `{"version":1,"class":"other","cases":[]}`,
		"stop count":      `{"version":1,"class":"valid","cases":[{"id":"a","title":"t","why":"w","steps":[{"do":"stop"}],"expect":[]}]}`,
		"unknown variant": `{"version":1,"class":"valid","cases":[{"id":"a","title":"t","why":"w","steps":[{"do":"edit","variant":"x"},{"do":"stop"}],"expect":["allow"]}]}`,
		"limit":           `{"version":1,"class":"documented_limit","cases":[{"id":"a","title":"t","why":"w","steps":[{"do":"stop"}],"expect":["allow"]}]}`,
		"trailing data":   `{"version":1,"class":"valid","cases":[]} {}`,
	} {
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "cases"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "cases", "x.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadCases(root, fixtures); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
