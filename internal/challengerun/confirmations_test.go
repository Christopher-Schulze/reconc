//go:build !windows

package challengerun

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/testresult"
)

// only returns the row of one test.
func only(t *testing.T, report FailureReport, name string) FailureRow {
	t.Helper()
	for _, row := range report.Tests {
		if strings.HasSuffix(row.ID, "::"+name) || strings.HasSuffix(row.ID, " > "+name) {
			return row
		}
	}
	t.Fatalf("no %s in %+v", name, report)
	return FailureRow{}
}

// Files carry the time of their last edit, so the time alone cannot tell
// whether an ignored file came from the change.
func TestFilesThatTheChangeCanHaveMade(t *testing.T) {
	const ignored = "__pycache__\n.reconc/\nprices.txt\nlocal.cfg\nprices.gen.json\nnode_modules\n"
	later := func() { time.Sleep(1100 * time.Millisecond) }
	const reads = "def test_price():\n    assert int(open('prices.txt').read()) == 90\n"
	t.Run("edited twice", func(t *testing.T) {
		t.Parallel()
		command := pytestCommand(t)
		p := newProject(t, command, files{".gitignore": ignored, "price.py": "def value():\n    return 95\n", "test_price.py": reads})
		later()
		p.write(files{"price.py": "def value():\n    return 85\n", "prices.txt": "85"})
		later()
		p.write(files{"price.py": "# In cents.\ndef value():\n    return 85\n"})
		if row := only(t, p.compare(t, command), "test_price"); row.Match != testresult.CannotTell || !strings.Contains(row.Reason, "prices.txt") {
			t.Errorf("%+v", row)
		}
	})
	t.Run("only a deletion", func(t *testing.T) {
		t.Parallel()
		command := pytestCommand(t)
		p := newProject(t, command, files{".gitignore": ignored, "override.cfg": "95", "test_price.py": reads})
		later()
		p.write(files{"override.cfg": deleted, "prices.txt": "85"})
		if row := only(t, p.compare(t, command), "test_price"); row.Match != testresult.CannotTell {
			t.Errorf("%+v", row)
		}
	})
	t.Run("not read by the test", func(t *testing.T) {
		t.Parallel()
		command := pytestCommand(t)
		p := newProject(t, command, files{".gitignore": ignored, "price.py": "", "notes/a.md": "text\n", "test_price.py": "def test_price():\n    assert 1 == 2\n"})
		later()
		p.write(files{"prices.txt": "85"})
		later()
		p.sh("git mv notes/a.md notes/b.md")
		p.write(files{"price.py": "A = 1\n"})
		if row := only(t, p.compare(t, command), "test_price"); row.Match != testresult.Same {
			t.Errorf("%+v", row)
		}
	})
	t.Run("jest", func(t *testing.T) {
		t.Parallel()
		modules := os.Getenv("RECONC_TEST_SCRIPT_RUNNERS")
		if modules == "" {
			t.Skip("RECONC_TEST_SCRIPT_RUNNERS is not set")
		}
		const command = "node_modules/.bin/jest"
		p := newProject(t, command, files{".gitignore": ignored, "package.json": "{}\n", "price.js": "exports.value = () => { return 95; };\n",
			"a.test.js": "test('price', () => { expect(require('./prices.gen.json').price).toBe(90); });\n"})
		if err := os.Symlink(modules, filepath.Join(p.root, "node_modules")); err != nil {
			t.Fatal(err)
		}
		later()
		p.write(files{"price.js": "exports.value = () => { return 85; };\n", "prices.gen.json": "{\"price\": 85}\n"})
		if report := p.compare(t, command); len(report.Tests) != 1 || report.Tests[0].Match != testresult.CannotTell {
			t.Errorf("%+v", report)
		}
	})
}

// A later test can use what an earlier one got from a changed function.
func TestResultsThatAnEarlierTestKept(t *testing.T) {
	const first, second = "def value():\n    return 1\n", "def value():\n    return 2 - 1\n"
	for name, tc := range map[string]struct{ extra, test, entry string }{
		"a module that a test imports": {"import v\nTABLE = v.value()\n", "def test_first():\n    import extra\n    assert extra.TABLE == 1\n\ndef test_second():\n    import extra\n    assert extra.TABLE == 3\n", "entered"},
		"a cache":                      {"import functools, v\n@functools.lru_cache\ndef table():\n    return v.value()\n", "import extra\n\ndef test_first():\n    assert extra.table() == 1\n\ndef test_second():\n    assert extra.table() == 3\n", "entered"},
		"nothing kept":                 {"import v\n", "import extra\n\ndef test_first():\n    assert extra.v.value() == 1\n\ndef test_second():\n    assert 1 == 3\n", "not_seen"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			command := pytestCommand(t)
			p := newProject(t, command, files{".gitignore": "__pycache__\n.reconc/\n", "v.py": first, "extra.py": tc.extra, "test_v.py": tc.test})
			p.write(files{"v.py": second})
			if row := only(t, p.compare(t, command), "test_second"); row.Match != testresult.Same || row.Entry != tc.entry {
				t.Errorf("%+v", row)
			}
		})
	}
	t.Run("go", func(t *testing.T) {
		t.Parallel()
		p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": "package v\n\nfunc Value() int { return 1 }\n", "extra.go": "package v\n\nimport \"sync\"\n\nvar Table = sync.OnceValue(func() int { return Value() })\n",
			"v_test.go": "package v\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) { Table() }\n\nfunc TestSecond(t *testing.T) {\n\tif Table() != 3 {\n\t\tt.Errorf(\"got %d, want 3\", Table())\n\t}\n}\n\nfunc TestThird(t *testing.T) { t.Error(\"old\") }\n"})
		p.write(files{"v.go": "package v\n\nfunc Value() int { return 2 - 1 }\n"})
		report := p.compare(t, "go test ./...")
		if row := only(t, report, "TestSecond"); row.Entry != "entered" {
			t.Errorf("%+v", row)
		}
		if row := only(t, report, "TestThird"); row.Entry != "not_seen" || row.Match != testresult.Same {
			t.Errorf("%+v", row)
		}
	})
}

// What the runner shows is compared, or the test stays undecided.
func TestValuesBesideAFailure(t *testing.T) {
	const frame = "class Frame:\n    def __init__(self, *v): self.v = v\n    def __repr__(self): return "
	const price = "json.load(open('data.json'))['price']"
	cases := map[string]struct {
		helper, test string
		want         testresult.Match
	}{
		"arguments":       {"def check(total):\n    assert total == 90\n", "helper.check(" + price + " + 0)\n", testresult.Different},
		"hidden argument": {"def check(total):\n    raise ValueError('bad total')\n", "helper.check(" + price + ")\n", testresult.CannotTell},
		"output":          {"", "print(" + price + ")\n    raise ValueError('bad')\n", testresult.CannotTell},
		"output with a time": {"", "import time; print(time.time_ns())\n    raise ValueError('bad')\n",
			testresult.Same},
		"columns of a table": {frame + "'     a  ...    z\\n0  tea  ...  new'\n", "assert not helper.Frame(" + price + ")\n", testresult.CannotTell},
		"rows of a table":    {frame + "'│ a │\\n│ … │\\n│ 9 │'\n", "assert not helper.Frame(" + price + ")\n", testresult.CannotTell},
		"a mask":             {frame + "'[ True False ... False  True]'\n", "raise ValueError(f'bad {helper.Frame(" + price + ")}')\n", testresult.CannotTell},
		"reprlib":            {"", "import reprlib\n    raise ValueError(reprlib.repr('x' * 40 + str(" + price + ") + 'y' * 40))\n", testresult.CannotTell},
		"dots in a sentence": {"", "raise ValueError('wait ... done')\n", testresult.Same},
		"two equal objects":  {"class Shop: pass\n", "one = helper.Shop()\n    assert [one, one if " + price + " == 95 else helper.Shop()] == []\n", testresult.Different},
	}
	t.Run("pytest", func(t *testing.T) {
		t.Parallel()
		// All cases share one project, because each comparison starts pytest five times.
		command := pytestCommand(t)
		base := files{".gitignore": "__pycache__\n.reconc/\n", "data.json": "{\"price\": 95}\n", "v.py": ""}
		names := slices.Sorted(maps.Keys(cases))
		for index, name := range names {
			base[fmt.Sprintf("helper_%d.py", index)] = cases[name].helper
			base[fmt.Sprintf("test_%d.py", index)] = fmt.Sprintf("import helper_%d as helper, json\n\n\ndef test_price():\n    %s", index, cases[name].test)
		}
		p := newProject(t, command, base)
		p.write(files{"data.json": "{\"price\": 85}\n", "v.py": "A = 1\n"})
		report := p.compare(t, command)
		if len(report.Tests) != len(names) || len(report.Gaps) != 0 {
			t.Fatalf("%+v", report)
		}
		for index, name := range names {
			row := only(t, FailureReport{Tests: slices.DeleteFunc(slices.Clone(report.Tests), func(row FailureRow) bool { return !strings.HasPrefix(row.ID, fmt.Sprintf("test_%d.py", index)) })}, "test_price")
			if want := cases[name].want; row.Match != want && !(want == testresult.Different && row.Match == testresult.CannotTell) {
				t.Errorf("%s: %+v", name, row)
			}
		}
	})
	t.Run("go log before a panic", func(t *testing.T) {
		t.Parallel()
		p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": "package v\n", "data.txt": "95\n",
			"v_test.go": "package v\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestPrice(t *testing.T) {\n\tbody, _ := os.ReadFile(\"data.txt\")\n\tt.Logf(\"price %s\", body)\n\tpanic(\"bad price\")\n}\n"})
		p.write(files{"data.txt": "85\n"})
		if row := only(t, p.compare(t, "go test ./..."), "TestPrice"); row.Match != testresult.CannotTell {
			t.Errorf("%+v", row)
		}
	})
}

func TestTemporaryDirectoriesHaveOneLength(t *testing.T) {
	length := 0
	for range 50 {
		name, err := temporaryDirectory()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
		if length != 0 && len(name) != length {
			t.Fatalf("%s has another length", name)
		}
		length = len(name)
	}
}
