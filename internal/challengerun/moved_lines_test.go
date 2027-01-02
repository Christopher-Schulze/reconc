package challengerun

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/testresult"
)

// statement is a line with an identity of its own: two lines with one text are still two.
// Only a copy keeps the identity, because nothing tells it from the line it was made of.
type statement struct {
	id   int
	text string
}

func written(lines []statement) string {
	var b strings.Builder
	for _, line := range lines {
		b.WriteString(line.text + "\n")
	}
	return b.String()
}

// A followed line is the same statement, not one that reads alike. Every file is a small
// program with many equal lines; the change inserts, removes, edits, moves and repeats some.
// The generator knows each statement, so it knows the answer.
func TestAFollowedLineIsTheSameStatement(t *testing.T) {
	const programs = 2_000
	random := rand.New(rand.NewSource(821))
	store := t.TempDir()
	compared := &versions{store: store}
	olds, news := make([][]statement, programs), make([][]statement, programs)
	next := 0
	fresh := func() statement {
		next++
		switch random.Intn(3) {
		case 0:
			return statement{next, []string{"}", "", "\tt.Fatal(\"old\")", "\tcheck(t)", "\tif err != nil {"}[random.Intn(5)]}
		default:
			return statement{next, fmt.Sprintf("\tstep(%d)", next)}
		}
	}
	for index := range programs {
		old := make([]statement, 4+random.Intn(24))
		for line := range old {
			old[line] = fresh()
		}
		now := append([]statement(nil), old...)
		for range 1 + random.Intn(4) {
			at := random.Intn(len(now) + 1)
			until := min(len(now), at+random.Intn(4))
			switch random.Intn(5) {
			case 0, 1:
				added := make([]statement, 1+random.Intn(5))
				for line := range added {
					added[line] = fresh()
				}
				now = append(now[:at:at], append(added, now[at:]...)...)
			case 2:
				now = append(now[:at:at], now[until:]...)
			case 3:
				if at < len(now) {
					now[at] = fresh()
				}
			default:
				// The same lines once more, as somebody copies a test.
				now = append(now[:until:until], append(append([]statement(nil), now[at:until]...), now[until:]...)...)
			}
		}
		olds[index], news[index] = old, now
		name := fmt.Sprintf("p%05d.go", index)
		compared.paths = append(compared.paths, name)
		for version, lines := range map[string][]statement{"old": old, "new": now} {
			path := filepath.Join(store, version, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(written(lines)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	moved, err := newMovedLines(context.Background(), compared, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	followed, kept, wrong := 0, 0, 0
	for index, old := range olds {
		file := moved.files[compared.paths[index]]
		if file == nil {
			continue
		}
		now := news[index]
		places := map[int]int{}
		for line, one := range now {
			places[one.id] = line + 1
		}
		for line, one := range old {
			if _, there := places[one.id]; there {
				kept++
			}
			place, known := file.line(line + 1)
			if !known {
				continue
			}
			followed++
			// Who removes a statement and writes the same one between the same neighbors has
			// the same statement again. An answer is wrong if the old one stands elsewhere.
			_, elsewhere := places[one.id]
			if place < 1 || place > len(now) || now[place-1].text != one.text || now[place-1].id != one.id && elsewhere {
				if wrong++; wrong <= 5 {
					t.Errorf("line %d of %s is not line %d:\n%s-----\n%s", line+1, compared.paths[index], place, written(old), written(now))
				}
			}
		}
	}
	t.Logf("%d statements stayed, %d followed, %d wrong", kept, followed, wrong)
	if followed*10 < kept*6 {
		t.Errorf("only %d of %d statements were followed", followed, kept)
	}
}

func TestFollowedPlaces(t *testing.T) {
	lines := func(text string) [][]byte { return splitLines([]byte(text)) }
	moved := &movedLines{
		files: map[string]*movedFile{
			"shop/a_test.go": followLines(lines("one\ntwo\nthree\n"), lines("new\none\ntwo\n3\n"), []hunk{{oldStart: 0, newStart: 1, newSize: 1}, {oldStart: 3, oldSize: 1, newStart: 4, newSize: 1}}),
			// Nobody can tell which of the two equal lines was added.
			"twin.py": followLines(lines("same\nend\n"), lines("same\nsame\nend\n"), []hunk{{oldStart: 0, newStart: 1, newSize: 1}}),
		},
		known: map[string][]string{"a_test.go": {"shop/a_test.go", "other/a_test.go"}, "twin.py": {"twin.py", "sub/twin.py"}},
	}
	for _, test := range []struct{ start, text, id, want string }{
		{"", "a_test.go:2: broken", "m.test/shop::TestA", "a_test.go:3: broken"},
		{"", "a_test.go:2: broken", "m.test/other::TestA", "a_test.go:2: broken"},
		{"", "a_test.go:3: broken", "m.test/shop::TestA", "a_test.go:3: broken"},
		{"", "\t<checkout>/shop/a_test.go:1 +0x1", "x::TestA", "\t<checkout>/shop/a_test.go:2 +0x1"},
		{"", "/usr/lib/go/shop/a_test.go:1", "x::TestA", "/usr/lib/go/shop/a_test.go:1"},
		{"", "twin.py:2: E", "twin.py::test", "twin.py:2: E"},
		{".", "twin.py:2: E", "twin.py::test", "twin.py:3: E"},
		{".", "  File \"twin.py\", line 1, in f", "twin.py::test", "  File \"twin.py\", line 1, in f"},
		{".", "at 12:30 the port 80:2 is shut", "twin.py::test", "at 12:30 the port 80:2 is shut"},
	} {
		moved.start = test.start
		if got, _ := moved.follow(test.text, test.id); got != test.want {
			t.Errorf("follow(%q, %q) from %q = %q, want %q", test.text, test.id, test.start, got, test.want)
		}
	}
}

// lineCase is one change of a project with an old failure.
type lineCase struct {
	name   string
	base   files
	change files
	match  testresult.Match
	moved  int
}

// expectMovedLines gives each case a directory of its own and compares all of them in one go,
// because a runner starts as long for one test file as for ten.
func expectMovedLines(t *testing.T, command string, project files, prepare func(root string), cases []lineCase) {
	t.Helper()
	place := func(index int) string { return fmt.Sprintf("case%02d/", index) }
	base, change := files{}, files{}
	for name, body := range project {
		base[name] = body
	}
	for index, test := range cases {
		for name, body := range test.base {
			base[place(index)+name] = body
		}
		for name, body := range test.change {
			change[place(index)+name] = body
		}
	}
	p := newProject(t, command, base)
	if prepare != nil {
		prepare(p.root)
	}
	p.write(change)
	report := p.compare(t, command)
	for index, test := range cases {
		var rows []FailureRow
		for _, row := range report.Tests {
			if strings.Contains(strings.ToLower(row.ID), strings.TrimSuffix(place(index), "/")) && (strings.Contains(row.ID, "Old") || strings.Contains(row.ID, "old")) {
				rows = append(rows, row)
			}
		}
		if len(rows) != 1 {
			t.Errorf("%s: %d rows of the old failure: %+v", test.name, len(rows), report)
			continue
		}
		row := rows[0]
		if row.Match != test.match || row.MovedLines != test.moved && test.match == testresult.Same {
			t.Errorf("%s: %s, %d moved (%s), want %s, %d\nbefore: %s\nnow: %s", test.name, row.Match, row.MovedLines, row.Reason, test.match, test.moved, row.PreviousMessage, row.Message)
		}
		if test.moved > 0 && test.match == testresult.Same && row.PreviousMessage == row.Message {
			t.Errorf("%s: the answer hides that the line moved: %s", test.name, row.Message)
		}
	}
}

func TestMovedLinesInGo(t *testing.T) {
	const helper = "package shop\n\nfunc Price() int { return 1 }\n\nfunc Must(ok bool) {\n\tif !ok {\n\t\tpanic(\"not ok\")\n\t}\n}\n"
	const extra = "func TestOther(t *testing.T) {\n\tif Price() == 0 {\n\t\tt.Fatal(\"price\")\n\t}\n}\n\n"
	const old = "func TestOld(t *testing.T) {\n\tif Price() == 1 || Price() == 2 {\n\t\tt.Fatal(\"service missing\")\n\t}\n}\n"
	const calls = "func TestOld(t *testing.T) {\n\tMust(false)\n}\n"
	const head = "package shop\n\nimport \"testing\"\n\n"
	two := strings.Replace(helper, "func Price() int { return 1 }", "// Price is two.\nfunc Price() int {\n\treturn 2\n}", 1)
	// These only differ in their test file, so each is a file of one package with names of its own.
	var cases []lineCase
	for index, test := range []struct {
		name, tests string
		match       testresult.Match
		moved       int
	}{
		{"an import above", "package shop\n\nimport (\n\t\"testing\"\n)\n\n" + extra + old, testresult.Same, 1},
		{"a test above", head + extra + strings.Replace(extra, "Other", "New", 1) + old, testresult.Same, 1},
		{"a test removed above", head + old, testresult.Same, 1},
		{"a test below", head + extra + old + "\n" + strings.Replace(extra, "Other", "New", 1), testresult.Same, 0},
		{"the failing line edited", "// One more line.\n" + head + extra + strings.Replace(old, "t.Fatal(", "t.Fatal( ", 1), testresult.Different, 0},
		{"another line with the same text", head + extra + strings.Replace(old, "\tif Price() == 1 ||", "\tif Price() == 1 {\n\t\tt.Fatal(\"service missing\")\n\t}\n\tif Price() == 1 ||", 1), testresult.Different, 0},
		{"another value", head + "import \"fmt\"\n\n" + extra + strings.Replace(old, "missing", "gone", 1) + "\nvar _ = fmt.Sprint\n", testresult.Different, 0},
	} {
		own := func(text string) string {
			return strings.NewReplacer("TestOther", fmt.Sprintf("TestCase%02dOther", index), "TestNew", fmt.Sprintf("TestCase%02dNew", index), "TestOld", fmt.Sprintf("TestCase%02dOld", index)).Replace(text)
		}
		file := fmt.Sprintf("../shop/case%02d_test.go", index)
		cases = append(cases, lineCase{test.name, files{file: own(head + extra + old)}, files{file: own(test.tests)}, test.match, test.moved})
	}
	// A panic ends its package, and these change the code as well.
	panics := files{"shop.go": helper, "shop_test.go": head + extra + calls}
	cases = append(cases,
		lineCase{"a changed function above a helper", panics, files{"shop.go": two}, testresult.Same, 1},
		lineCase{"both files", panics, files{"shop.go": two, "shop_test.go": head + calls}, testresult.Same, 2},
		lineCase{"one more frame", panics, files{"shop.go": strings.Replace(helper, "\tif !ok {\n\t\tpanic(\"not ok\")\n\t}\n", "\tmust(ok)\n", 1) + "\nfunc must(ok bool) {\n\tif !ok {\n\t\tpanic(\"not ok\")\n\t}\n}\n"}, testresult.Different, 0})
	expectMovedLines(t, "go test ./...", files{"go.mod": "module m.test\n\ngo 1.27\n", "shop/shop.go": helper}, nil, cases)
}

func TestMovedLinesInPytest(t *testing.T) {
	python := os.Getenv("RECONC_TEST_PYTEST")
	if python == "" {
		t.Skip("no pytest: set RECONC_TEST_PYTEST to a python that has it")
	}
	const shop = "def price():\n    return 1\n\n\ndef must(ok):\n    if not ok:\n        raise ValueError(\"not ok\")\n"
	const head, other = "from .shop import must, price\n\n\n", "def test_other():\n    assert price() != 0\n\n\n"
	const old = "def test_old():\n    must(price() == 0)\n"
	base := files{"__init__.py": "", "shop.py": shop, "test_shop.py": head + other + old}
	two := strings.Replace(shop, "    return 1\n", "    # two\n    return 2\n", 1)
	expectMovedLines(t, python+" -m pytest", nil, nil, []lineCase{
		{"an import above", base, files{"test_shop.py": "import os\n" + head + other + old + "\n\nNAME = os.name\n"}, testresult.Same, 1},
		{"a test above", base, files{"test_shop.py": head + other + strings.Replace(other, "other", "new", 1) + old}, testresult.Same, 1},
		{"a test removed above", base, files{"test_shop.py": head + old}, testresult.Same, 1},
		{"a changed function above a helper", base, files{"shop.py": two}, testresult.Same, 1},
		{"both files", base, files{"shop.py": two, "test_shop.py": head + old}, testresult.Same, 2},
		{"the failing line edited", base, files{"test_shop.py": "# One more line.\n" + head + other + "def test_old():\n    must(0 == price())\n"}, testresult.Different, 0},
	})
}

func TestMovedLinesInScripts(t *testing.T) {
	packages := os.Getenv("RECONC_TEST_SCRIPT_RUNNERS")
	if packages == "" {
		t.Skip("RECONC_TEST_SCRIPT_RUNNERS names no node_modules; see scripts/tests/fetch-script-runners.sh")
	}
	for _, runner := range []struct{ name, command, program, head, export, file string }{
		{"vitest", "npx vitest run", "npx", "import { test, expect } from 'vitest';\nimport { price, must } from './shop.mjs';\n", "export ", "shop.test.mjs"},
		{"jest", "npm test", "npm", "const { price, must } = require('./shop.js');\n", "", "shop.test.js"},
		{"bun", "bun test", "bun", "import { test, expect } from 'bun:test';\nimport { price, must } from './shop.mjs';\n", "export ", "shop.test.mjs"},
		{"node", "node --test", "node", "import { test } from 'node:test';\nimport { price, must } from './shop.mjs';\n", "export ", "shop.test.mjs"},
	} {
		t.Run(runner.name, func(t *testing.T) {
			if _, err := exec.LookPath(runner.program); err != nil {
				t.Skip(err)
			}
			source, tail := "shop.mjs", ""
			if runner.export == "" {
				source, tail = "shop.js", "module.exports = { price, must };\n"
			}
			shop := runner.export + "function price() {\n  return 1;\n}\n\n" + runner.export + "function must(ok) {\n  if (!ok) {\n    throw new Error('not ok');\n  }\n}\n" + tail
			changed := strings.Replace(shop, "  return 1;\n", "  // two\n  return 2;\n", 1)
			var cases []lineCase
			for index, test := range []struct {
				name   string
				change func(other, old string) files
				match  testresult.Match
				moved  int
			}{
				{"a test above", func(other, old string) files {
					return files{runner.file: runner.head + other + strings.Replace(other, "other", "new", 1) + old}
				}, testresult.Same, 1},
				{"a test removed above", func(_, old string) files { return files{runner.file: runner.head + old} }, testresult.Same, 1},
				{"both files", func(other, old string) files {
					return files{source: changed, runner.file: "// one more line\n" + runner.head + other + old}
				}, testresult.Same, 2},
				{"the failing line edited", func(other, old string) files {
					return files{runner.file: "// One more line.\n" + runner.head + other + strings.Replace(old, "price() === 0", "0 === price()", 1)}
				}, testresult.Different, 0},
			} {
				// These runners name a test by its title alone.
				title := fmt.Sprintf("case%02d ", index)
				other := "\ntest('" + title + "other', () => {\n  must(price() !== 0);\n});\n"
				old := "\ntest('" + title + "old', () => {\n  must(price() === 0);\n});\n"
				cases = append(cases, lineCase{test.name, files{source: shop, runner.file: runner.head + other + old}, test.change(other, old), test.match, test.moved})
			}
			expectMovedLines(t, runner.command, files{"package.json": "{\"private\":true,\"scripts\":{\"test\":\"jest\"},\"jest\":{\"maxWorkers\":2}}\n", ".gitignore": "node_modules\n"}, func(root string) {
				if err := os.Symlink(packages, filepath.Join(root, "node_modules")); err != nil {
					t.Fatal(err)
				}
			}, cases)
		})
	}
}
