//go:build !windows

package challengerun

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/challenge"
)

func describe(parts []challenge.Part) []string {
	var described []string
	for _, part := range parts {
		described = append(described, fmt.Sprintf("%s:%d-%d %s %d %s", part.Path, part.Start, part.End, part.Kind, part.Lines, part.State))
	}
	slices.Sort(described)
	return described
}

const goCart = `package v

import "errors"

// Total adds.
func Total(price, count int) (int, error) {
	if count < 0 {
		return 0, errors.New("count")
	}
	sum := price * count
	return sum, nil
}

func Size() int { return 1 }
`

func TestDetailFindsTheLines(t *testing.T) {
	for _, test := range []struct {
		name          string
		command       string
		base, change  files
		result        challenge.Result
		parts         []string
		code, checked int
	}{
		{
			name: "go", command: "go test ./...",
			base: files{"go.mod": goModule, "cart.go": goCart, "gone.go": "package v\n\nfunc gone() {}\n",
				"cart_test.go": goTest("Total", "\tif sum, _ := Total(2, 3); sum != 6 {\n\t\tt.Fatal(sum)\n\t}")},
			change: files{
				"gone.go": deleted,
				"new.go":  "package v\n\n// Rate is used by cart.go.\nfunc Rate() int { return 10 }\n",
				"cart.go": `package v

// Total adds and gives a discount.
func Total(price, count int) (int, error) {
	sum := price * count
	if count > 5 {
		sum -= Rate()
	}
	if count > 100 {
		sum -= 50
	}
	unused := sum
	_ = unused
	return sum, nil
}

func Size() int { return  1 }
`,
				"rate_test.go": goTest("Rate", "\tif sum, _ := Total(2, 10); sum != 10 {\n\t\tt.Fatal(sum)\n\t}"),
			},
			result: challenge.PartlyUnnoticed,
			parts: []string{
				"cart.go:3-3 hunk 1 not_checkable",
				"cart.go:5-4 hunk 3 not_checkable",
				"cart.go:6-13 hunk 8 noticed",
				"gone.go:1-0 file 2 unnoticed",
				"new.go:1-4 file 1 not_checkable",
				"new.go:4-4 function 0 noticed", "new.go:4-4 statement 1 noticed",
			},
			code: 16, checked: 11,
		},
		{
			name: "python", command: "python3 -m unittest",
			base: files{"cart.py": "def total(price, count):\n    if count < 0:\n        raise ValueError\n    return price * count\n\n\ndef name():\n    return 'cart'\n",
				"test_cart.py": "import unittest\nimport cart\n\n\nclass T(unittest.TestCase):\n    def test_total(self):\n        self.assertEqual(cart.total(2, 3), 6)\n"},
			change: files{
				"cart.py":      "# A comment.\ndef total(price, count):\n    result = price * count\n    if count > 5:\n        result -= 10\n    return result\n\n\ndef name():\n    return 'basket'\n",
				"test_rate.py": "import unittest\nimport cart\n\n\nclass R(unittest.TestCase):\n    def test_rate(self):\n        self.assertEqual(cart.total(2, 10), 10)\n",
			},
			result: challenge.PartlyUnnoticed,
			parts:  []string{"cart.py:10-10 hunk 1 unnoticed", "cart.py:3-6 hunk 4 noticed"},
			code:   5, checked: 5,
		},
		{
			name: "typescript", command: "bun test",
			base: files{"package.json": "{}\n", "cart.ts": "export const total = (price: number, count: number) => {\n  return price * count\n}\n\nexport const name = 'cart'\n\nexport const size = 1\n",
				"cart.test.ts": "import { expect, test } from 'bun:test'\nimport { total } from './cart'\ntest('total', () => expect(total(2, 3)).toBe(6))\n"},
			change: files{
				"cart.ts":      "export const total = (price: number, count: number) => {\n  return count > 5 ? price * count - 10 : price * count\n}\n\n/* A name\n   for the page. */\nexport const name = 'basket'\n\nexport const size =   1\n",
				"idle.ts":      "export const idle = true\n",
				"rate.test.ts": "import { expect, test } from 'bun:test'\nimport { total } from './cart'\ntest('rate', () => expect(total(2, 10)).toBe(10))\n",
			},
			result: challenge.PartlyUnnoticed,
			parts:  []string{"cart.ts:2-2 hunk 1 noticed", "cart.ts:5-7 hunk 1 unnoticed", "idle.ts:1-1 file 1 not_loaded"},
			code:   3, checked: 3,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if program, _, _ := strings.Cut(test.command, " "); program != "sh" {
				if _, err := exec.LookPath(program); err != nil {
					t.Skipf("%s is not installed", program)
				}
			}
			project := newProject(t, test.command, test.base)
			project.write(test.change)
			project.prove()
			before := project.fingerprint()
			report := project.challenge(Options{Detail: true})
			if report.Detail == nil {
				t.Fatalf("no detail: %+v", report.Receipt)
			}
			if got := describe(report.Detail.Parts); !slices.Equal(got, test.parts) {
				t.Errorf("parts\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(test.parts, "\n"))
			}
			if report.Detail.CodeLines != test.code || report.Detail.CheckedLines != test.checked {
				t.Errorf("checked %d of %d, want %d of %d", report.Detail.CheckedLines, report.Detail.CodeLines, test.checked, test.code)
			}
			project.expect(report, test.result, "")
			if project.fingerprint() != before {
				t.Error("the repository changed")
			}
			again := project.challenge(Options{Detail: true, Refresh: true})
			if !slices.Equal(describe(again.Detail.Parts), describe(report.Detail.Parts)) || again.Result != report.Result {
				t.Errorf("a second run differs: %v", describe(again.Detail.Parts))
			}
		})
	}
}

func TestTakingTheOnlyPartBackGivesTheOldBytes(t *testing.T) {
	t.Parallel()
	for name, pair := range map[string][2]string{
		"replaced":              {"a\nb\nc\n", "a\nB\nc\n"},
		"added at the start":    {"b\n", "a\nb\n"},
		"added at the end":      {"a\n", "a\nb\n"},
		"added in the middle":   {"a\nc\n", "a\nb\nc\n"},
		"removed at the start":  {"a\nb\n", "b\n"},
		"removed at the end":    {"a\nb\n", "a\n"},
		"removed in the middle": {"a\nb\nc\n", "a\nc\n"},
		"crlf":                  {"a\r\nb\r\nc\r\n", "a\r\nx\r\ny\r\nc\r\n"},
		"line ends changed":     {"a\r\nb\r\n", "a\nb\n"},
		"final newline removed": {"a\nb\n", "a\nb"},
		"final newline added":   {"a\nb", "a\nb\n"},
		"no final newlines":     {"a\nb", "a\nc"},
		"other encoding":        {"a\n\xe4\xff\nb\n", "a\n\xf6\nb\n"},
		"empty before":          {"", "a\n"},
		"empty after":           {"a\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, store := t.TempDir(), filepath.Join(t.TempDir(), "store")
			project := &project{t: t, root: root}
			project.write(files{"file.go": pair[1]})
			kept := &versions{root: root, store: store, paths: []string{"file.go"}, present: map[string]content{}}
			stored := &challengeStore{t: t, root: store}
			stored.write("old/file.go", pair[0])
			stored.write("new/file.go", pair[1])
			hunks, err := kept.hunks(context.Background())
			if err != nil || len(hunks["file.go"]) != 1 {
				t.Fatalf("hunks = %v, %v", hunks, err)
			}
			one := hunks["file.go"][0]
			part := challenge.Part{Path: "file.go", Kind: challenge.PartHunk,
				Start: lineIndex(one.newStart, one.newSize) + 1, OldStart: lineIndex(one.oldStart, one.oldSize) + 1}
			part.End, part.OldEnd = part.Start+one.newSize-1, part.OldStart+one.oldSize-1
			body, err := kept.without(part)
			if err != nil || string(body) != pair[0] {
				t.Fatalf("got %q, %v; want %q", body, err, pair[0])
			}
		})
	}
}

type challengeStore struct {
	t    *testing.T
	root string
}

func (store *challengeStore) write(path, body string) {
	store.t.Helper()
	(&project{t: store.t, root: store.root}).write(files{path: body})
}

func TestNoise(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, body string
		want       int
	}{
		{"a.go", "// one\n\n\t/* two\n three */\nx := 1 // four\n", 4},
		{"a.go", "//go:build linux\n// +build linux\n//go:embed a\n", 0},
		{"a.go", "// #include <a.h>\nimport \"C\"\n", 0},
		{"a.go", "/* a */ x()\n", 0},
		{"a.go", "package a\n//line a.y:900\nfunc _() {\n\tx()\n}\n", 3},
		{"a.go", "package a\ntype T int\nvar _ I = T(0)\nvar _, _ I = &T{}, new(T)\nvar _ = (*b.T)(nil)\ntype _ = T\nconst _ = uint(1)\n", 5},
		{"a.go", "package a\nvar _ = b.T(0)\nvar _ = add()\nvar _ = <-c\nvar _, x = 1, 2\nvar _ = func() int { return add() }()\n", 0},
		{"a.go", "package a\nvar (\n\t_ I = (*T)(nil)\n\tx = 1\n)\nconst (\n\ta = iota\n\t_\n\tb\n)\n", 1},
		{"a.go", "package a\nfunc _( {\n", 0},
		{"a.py", "#!/usr/bin/env python3\n# one\nx = 1\n", 1},
		{"a.c", "#include <a.h>\n// one\n", 1},
		{"a.sql", "-- one\nselect 1;\n", 1},
		{"a.unknown", "// one\n# two\n", 0},
		{"a.php", "#[Attribute]\n// one\n", 1},
	} {
		if got := noiseOf(test.name, []byte(test.body)).count(0, countLines([]byte(test.body))); got != test.want {
			t.Errorf("%s %q: noise %d, want %d", test.name, test.body, got, test.want)
		}
	}
	lines := func(text string) [][]byte { return splitLines([]byte(text)) }
	for _, test := range []struct {
		name, before, after string
		want                bool
	}{
		{"a.go", "a  = 1\n", "\ta = 1\n", true},
		{"a.go", "a := 1\n", "a := 2\n", false},
		{"a.go", "a := \"x  y\"\n", "a := \"x y\"\n", false},
		{"a.go", "ab()\n", "a b()\n", false},
		{"a.py", "    a = 1\n", "a = 1\n", false},
		{"a.py", "a = 1  \n", "a = 1\n", true},
	} {
		if got := sameLayoutFree(test.name, lines(test.before), lines(test.after)); got != test.want {
			t.Errorf("%s: %q and %q equal in layout = %t", test.name, test.before, test.after, got)
		}
	}
}

func TestRustTestModules(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		body string
		want []lineRange
	}{
		"module at the end":     {"fn a() {}\n#[cfg(test)]\nmod tests {\n    fn t() {}\n}\n", []lineRange{{2, 5}}},
		"code after the module": {"#[cfg(test)]\nmod tests {\n    fn t() {}\n}\nfn a() {}\n", []lineRange{{1, 4}}},
		"on one line":           {"#[cfg(test)] mod tests {}\nfn a() {}\n", []lineRange{{1, 1}}},
		"more attributes":       {"#[cfg(test)]\n#[allow(dead_code)]\npub(crate) mod tests {\n}\n", []lineRange{{1, 4}}},
		"an import":             {"#[cfg(test)]\nuse std::fs;\nfn a() {}\n", nil},
		"a function":            {"#[cfg(test)]\nfn helper() {}\nfn a() {}\n", nil},
		"a module elsewhere":    {"#[cfg(test)]\nmod tests;\nfn a() {}\n", nil},
		"inside a module":       {"mod a {\n    #[cfg(test)]\n    mod tests {\n        fn t() {\n        }\n    }\n    fn b() {}\n}\n", []lineRange{{2, 6}}},
	} {
		if got := rustTestModules("lib.rs", splitLines([]byte(test.body))); !slices.Equal(got, test.want) {
			t.Errorf("%s: %v, want %v", name, got, test.want)
		}
	}
}

func TestShortBudgetKeepsFinishedParts(t *testing.T) {
	t.Parallel()
	base, change := files{"test.sh": "sleep 0.5\nsh a.sh\n"}, files{}
	var before, after strings.Builder
	for line := range 40 {
		fmt.Fprintf(&before, "echo %d\ntrue\n", line)
		fmt.Fprintf(&after, "echo x%d\ntrue\n", line)
	}
	base["a.sh"], change["a.sh"] = before.String(), after.String()
	project := newProject(t, "sh test.sh", base)
	project.write(change)
	project.prove()
	// Long enough for a first part on a busy machine, too short for all.
	const budget = 4 * time.Second
	started := time.Now()
	report := project.challenge(Options{Detail: true, Budget: budget})
	if elapsed := time.Since(started); elapsed > budget+2*time.Second {
		t.Errorf("a budget of %s took %s", budget, elapsed)
	}
	if report.Detail == nil || report.Detail.CheckedLines == 0 || report.Detail.CheckedLines == report.Detail.CodeLines {
		t.Fatalf("detail = %+v", report.Detail)
	}
	if last := report.Detail.Parts[len(report.Detail.Parts)-1]; last.State != challenge.NotTried {
		t.Errorf("the last part is %s", last.State)
	}
	project.expect(report, challenge.Unnoticed, "")
	project.expectNoCopy()
}

func TestAdditionsAreSeparatedFromChanges(t *testing.T) {
	lines := splitLines([]byte("alpha 2\n\nnew1\nnew2\n\nbeta 2\n"))
	for _, tc := range []struct {
		one  hunk
		want []hunk
	}{
		{hunk{1, 1, 1, 4}, []hunk{{1, 1, 1, 1}, {1, 0, 2, 3}}},
		{hunk{5, 1, 3, 4}, []hunk{{4, 0, 3, 3}, {5, 1, 6, 1}}},
		{hunk{1, 1, 3, 2}, []hunk{{1, 1, 3, 2}}},
		{hunk{1, 0, 1, 4}, []hunk{{1, 0, 1, 4}}},
	} {
		if got := separateAdditions([]hunk{tc.one}, splitLines([]byte("alpha 1\n\n\n\nbeta 1\n")), lines, nil); !slices.Equal(got, tc.want) {
			t.Errorf("%v: %v, want %v", tc.one, got, tc.want)
		}
	}
}

// Every cut keeps all lines in their order, so taking all parts back gives the
// old text.
func TestFunctionsSideBySideAreSeparated(t *testing.T) {
	for _, tc := range []struct {
		name, before, now string
		want              []hunk
	}{
		{"both changed", "A1 B1", "A2 B2", []hunk{{1, 1, 1, 1}, {2, 1, 2, 1}}},
		{"one added between", "A1 B1", "A2 N1 B2", []hunk{{1, 1, 1, 1}, {1, 0, 2, 1}, {2, 1, 3, 1}}},
		{"one added in front", "A1", "N1 A2", []hunk{{0, 0, 1, 1}, {1, 1, 2, 1}}},
		{"one added behind", "A1", "A2 N1", []hunk{{1, 1, 1, 1}, {1, 0, 2, 1}}},
		{"one removed between", "A1 G1 B1", "A2 B2", []hunk{{1, 2, 1, 1}, {3, 1, 2, 1}}},
		{"one removed in front", "G1 A1", "A2", []hunk{{1, 2, 1, 1}}},
		{"one renamed", "A1 B1", "A2 C2", []hunk{{1, 1, 1, 1}, {2, 1, 2, 1}}},
		{"another order", "A1 B1", "B2 A2", []hunk{{1, 1, 1, 1}, {2, 1, 2, 1}}},
		{"one only", "A1", "A2", []hunk{{1, 1, 1, 1}}},
	} {
		for extension, form := range map[string]string{".go": "func %s() int { return %s }\n", ".py": "def %s(): return %s\n", ".js": "const %s = () => %s;\n"} {
			text := func(words string) [][]byte {
				body := ""
				for word := range strings.FieldsSeq(words) {
					body += fmt.Sprintf(form, word[:1], word[1:])
				}
				return splitLines([]byte(body))
			}
			before, now := text(tc.before), text(tc.now)
			whole := hunk{1, len(before), 1, len(now)}
			got := separateFunctions("x"+extension, []hunk{whole}, before, now)
			if tc.name != "another order" && !slices.Equal(got, tc.want) {
				t.Errorf("%s %s: %v, want %v", tc.name, extension, got, tc.want)
			}
			oldAt, newAt := 0, 0
			for _, one := range got {
				if lineIndex(one.oldStart, one.oldSize) != oldAt || lineIndex(one.newStart, one.newSize) != newAt {
					t.Errorf("%s %s: a gap in %v", tc.name, extension, got)
				}
				oldAt, newAt = oldAt+one.oldSize, newAt+one.newSize
			}
			if oldAt != len(before) || newAt != len(now) {
				t.Errorf("%s %s: lost lines in %v", tc.name, extension, got)
			}
		}
	}
}

func TestChangedFunctionsSideBySide(t *testing.T) {
	for _, tc := range []struct {
		name, command, place string
		base, edit           files
	}{
		{"go", "go test ./...", "fees.go:4 in Cap", files{"go.mod": goModule, "fees.go": "package v\n\nfunc Fee() int { return 1 }\nfunc Cap() int { return 100 }\n"},
			files{"fees.go": "package v\n\nfunc Fee() int { return 2 }\nfunc Cap() int { return 200 }\n", "fees_test.go": goTest("Fee", "\tif Fee() != 2 {\n\t\tt.Fatal()\n\t}")}},
		{"python", "python3 -B -m unittest", "fees.py:2 in cap", files{"fees.py": "def fee(): return 1\ndef cap(): return 100\n"},
			files{"fees.py": "def fee(): return 2\ndef cap(): return 200\n", "test_fees.py": "import unittest, fees\n\nclass T(unittest.TestCase):\n    def test_fee(self):\n        self.assertEqual(fees.fee(), 2)\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if program, _, _ := strings.Cut(tc.command, " "); program != "go" {
				if _, err := exec.LookPath(program); err != nil {
					t.Skip(err)
				}
			}
			p := newProject(t, tc.command, tc.base)
			p.write(tc.edit)
			p.prove()
			for _, options := range []Options{{}, {Detail: true}} {
				report := p.challenge(options)
				p.expect(report, challenge.PartlyUnnoticed, "")
				if !slices.ContainsFunc(report.Detail.Parts, func(part challenge.Part) bool {
					return part.State == challenge.PartUnnoticed && part.Place() == tc.place
				}) {
					t.Errorf("%+v", report.Detail)
				}
			}
		})
	}
}
