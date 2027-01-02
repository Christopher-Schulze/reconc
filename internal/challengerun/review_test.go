//go:build !windows

package challengerun

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/testresult"
	"reconc.dev/reconc/internal/testtemp"
)

type wantRow struct {
	reason, entry string
	match         testresult.Match
}

func (p *project) compare(t *testing.T, command string) FailureReport {
	t.Helper()
	report, err := Failures(t.Context(), FailureOptions{Repo: p.root, Base: "HEAD", Command: command})
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func expectRows(t *testing.T, report FailureReport, clear bool, gaps string, want map[string]wantRow) {
	t.Helper()
	if report.Clear() != clear || !strings.Contains(strings.Join(report.Gaps, "\n"), gaps) || gaps == "" && len(report.Gaps) != 0 {
		t.Errorf("clear %v, gaps %v", report.Clear(), report.Gaps)
	}
	if len(report.Tests) != len(want) {
		t.Errorf("%d rows, want %d", len(report.Tests), len(want))
	}
	for _, row := range report.Tests {
		_, name, _ := strings.Cut(row.ID, "::")
		if strings.HasPrefix(row.ID, "m.test/b") {
			name = "b:" + name
		}
		expected, ok := want[name]
		if !ok || row.Match != expected.match || row.Reason != expected.reason || !strings.Contains(row.Entry+" "+row.Observation, expected.entry) {
			t.Errorf("%+v", row)
		}
	}
}

func TestReviewedGoFailures(t *testing.T) {
	testtemp.WithVet(t)
	const module = "module m.test\n\ngo 1.27\n"
	const head = "package shop\nimport \"testing\"\n"
	const cost, changed = "package shop\nfunc V() int { return 1 }\n", "package shop\nfunc V() int { return 2 }\n"
	old := wantRow{"", "not_seen", testresult.Same}
	regression := wantRow{"passed before", "entered V", testresult.CannotTell}
	for _, tc := range []struct {
		name, command string
		base, edit    files
		clear         bool
		gaps          string
		want          map[string]wantRow
	}{
		{"parent fails after its subtests pass", "go test ./...",
			files{"a_test.go": head + "func TestOld(t *testing.T) { t.Error(\"old\") }\nfunc TestParent(t *testing.T) { t.Run(\"sub\", func(t *testing.T) {}); if V() != 1 { t.Error(\"broke\") } }\n"},
			files{}, false, "", map[string]wantRow{"TestOld": old, "TestParent": regression}},
		{"parent fails beside its child", "go test ./...",
			files{"a_test.go": head + "func TestP(t *testing.T) { t.Run(\"c\", func(t *testing.T) { t.Error(\"child\") }); t.Fatal(\"own\") }\n"},
			files{}, true, "", map[string]wantRow{"TestP": old, "TestP/c": old}},
		{"a crash hides a later regression", "go test ./...",
			files{"a_test.go": head + "func TestAOld(t *testing.T) { panic(\"old\") }\nfunc TestLater(t *testing.T) { if V() != 1 { t.Error(\"broke\") } }\n"},
			files{}, false, "", map[string]wantRow{"TestAOld": old, "TestLater": regression}},
		{"failfast and verbose flags", "go test -v -failfast ./...",
			files{"a_test.go": head + "func TestAOld(t *testing.T) { t.Error(\"old\") }\nfunc TestLater(t *testing.T) { if V() != 1 { t.Error(\"broke\") } }\n"},
			files{}, false, "", map[string]wantRow{"TestAOld": old, "TestLater": regression}},
		{"chained commands", "go test ./... && go test -run X ./...",
			files{"a_test.go": head + "func TestOld(t *testing.T) { t.Error(\"old\") }\n"},
			files{}, false, "a failure can hide the later ones", map[string]wantRow{"TestOld": old}},
		{"vet before the tests", "go vet ./... && go test ./...",
			files{"a_test.go": head + "func TestOld(t *testing.T) { t.Error(\"old\") }\nfunc TestSkipped(t *testing.T) { t.Skip() }\n"},
			files{}, true, "", map[string]wantRow{"TestOld": old}},
		{"a new test", "go test ./...",
			files{"a_test.go": head + "var _ = testing.Short\n"},
			files{"b_test.go": head + "func TestNew(t *testing.T) { t.Error(\"new\") }\n"},
			false, "", map[string]wantRow{"TestNew": {"new test, not present before", "not_seen", testresult.CannotTell}}},
		{"an unstable test beside others", "go test ./...",
			files{"a_test.go": "package shop\nimport (\"testing\"; \"time\")\nfunc TestFlaky(t *testing.T) { t.Error(time.Now().UnixNano()) }\nfunc TestOld(t *testing.T) { t.Error(\"old\") }\n"},
			files{}, false, "", map[string]wantRow{"TestFlaky": {"diagnostic varies across runs", "not_seen", testresult.CannotTell}, "TestOld": old}},
		{"same name in another package", "go test ./...",
			files{"a/a.go": "package a\nfunc V() int { return 1 }\n", "a/a_test.go": strings.Replace(head, "shop", "a", 1) + "func TestX(t *testing.T) { t.Error(\"old\") }\n",
				"b/b_test.go": "package b\nimport (\"testing\"; \"m.test/a\")\nfunc TestX(t *testing.T) { a.V() }\n"},
			files{"shop.go": cost, "a/a.go": "package a\nfunc V() int { return 2 }\n"}, true, "", map[string]wantRow{"TestX": old}},
		{"two init functions and a moved file", "go test ./...",
			files{"init.go": "package shop\nvar n int\nfunc init() { n = 1 }\nfunc init() { n += 1 }\n", "moved.go": "package shop\nfunc Moved() int { return n }\n",
				"a_test.go": head + "func TestOld(t *testing.T) { Moved(); t.Error(\"old\") }\n"},
			files{"init.go": "package shop\nvar n int\nfunc init() { n = 1 }\nfunc init() { n += 1 }\nfunc Unused() int { return 3 }\n", "moved.go": "", "new.go": "package shop\nfunc Moved() int { return n }\n"},
			true, "", map[string]wantRow{"TestOld": old}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := files{"go.mod": module, "shop.go": cost}
			for name, body := range tc.base {
				base[name] = body
			}
			p := newProject(t, "go test ./...", base)
			p.write(files{"shop.go": changed})
			for name, body := range tc.edit {
				if body == "" {
					if err := os.Remove(filepath.Join(p.root, name)); err != nil {
						t.Fatal(err)
					}
					continue
				}
				p.write(files{name: body})
			}
			expectRows(t, p.compare(t, tc.command), tc.clear, tc.gaps, tc.want)
		})
	}
}

func TestReviewedDiagnosticRoots(t *testing.T) {
	const root = "/tmp/rc-12"
	for text, want := range map[string]string{
		"{/tmp/rc-12/a}": "{<tmp>/a}", "file:///tmp/rc-12/a": "file://<tmp>/a", "/tmp/rc-12, next": "<tmp>, next",
		"/tmp/rc-123/a": "/tmp/rc-123/a", "/other/tmp/rc-12/a": "/other/tmp/rc-12/a",
	} {
		if got := diagnosticRoot(text, root, "<tmp>"); got != want {
			t.Errorf("%q: %q", text, got)
		}
	}
}

func TestReviewedPathCase(t *testing.T) {
	p := newProject(t, "go test ./...", files{"go.mod": "module m.test\n\ngo 1.27\n", "a_test.go": "package shop\nimport \"testing\"\nfunc TestOld(t *testing.T) { t.Error(\"old\") }\n"})
	// The last directory is a number, so the one above it changes its case.
	above := filepath.Dir(p.root)
	other := filepath.Join(filepath.Dir(above), strings.ToUpper(filepath.Base(above)), filepath.Base(p.root))
	if info, err := os.Stat(other); err != nil || !info.IsDir() || other == p.root {
		t.Skip("the file system tells letter case apart")
	}
	p.write(files{"shop.go": "package shop\nfunc V() {}\n"})
	report, err := Failures(t.Context(), FailureOptions{Repo: other, Base: "HEAD", Command: "go test ./..."})
	if err != nil || !report.Clear() {
		t.Fatalf("%+v %v", report, err)
	}
}

// pytestCommand is a pytest of the machine, for example from
// scripts/tests/fetch-pytest.sh. Without one these tests skip.
func pytestCommand(t *testing.T) string {
	t.Helper()
	if python := os.Getenv("RECONC_TEST_PYTEST"); python != "" {
		return python + " -m pytest -q -p no:cacheprovider"
	}
	if err := exec.Command("python3", "-m", "pytest", "--version").Run(); err != nil {
		t.Skip("no pytest: set RECONC_TEST_PYTEST to a python that has it")
	}
	return "python3 -m pytest -q -p no:cacheprovider"
}

func TestReviewedPythonFailures(t *testing.T) {
	command := pytestCommand(t)
	old := wantRow{"", "not_seen", testresult.Same}
	for _, tc := range []struct {
		name       string
		base, edit files
		clear      bool
		want       map[string]wantRow
	}{
		{"another cause", files{"shop.py": "def load(e):\n    try:\n        raise e('x')\n    except Exception as err:\n        raise RuntimeError('failed') from err\n\nKIND = KeyError\n", "test_a.py": "import shop\n\ndef test_load():\n    shop.load(shop.KIND)\n"},
			files{"shop.py": "def load(e):\n    try:\n        raise e('x')\n    except Exception as err:\n        raise RuntimeError('failed') from err\n\nKIND = OSError\n"},
			false, map[string]wantRow{"test_load": {"different failure", "no changed function", testresult.Different}}},
		{"function below a try that starts with if", files{"shop.py": "try:\n    def cost(n):\n        if n:\n            return 1\n        return 0\nexcept ImportError:\n    pass\n", "test_a.py": "import shop\n\ndef test_old():\n    shop.cost(1)\n    assert False, 'old'\n"},
			files{"shop.py": "try:\n    def cost(n):\n        if n:\n            return 2\n        return 0\nexcept ImportError:\n    pass\n"},
			false, map[string]wantRow{"test_old": {"", "entered cost shop.py:2", testresult.Same}}},
		{"address of a called function", files{"shop.py": "V = 1\nclass Shop:\n    def v(self):\n        return V\ndef v():\n    return V\n", "test_a.py": "import shop\n\ndef test_a():\n    junk = [object() for _ in range(id(object()) % 9973)]\n    assert shop.v() == 7\n\ndef test_b():\n    junk = [object() for _ in range(id(object()) % 9973)]\n    assert shop.Shop().v() == 7\n"},
			files{"shop.py": "V = 1\nclass Shop:\n    def v(self):\n        return V\ndef v():\n    return V\nW = 3\n"},
			false, map[string]wantRow{"test_a": {"", "no changed function", testresult.Same}, "test_b": {"", "no changed function", testresult.Same}}},
		{"stop at the first failure and quiet settings", files{"pytest.ini": "[pytest]\naddopts = -x -q -q\n", "shop.py": "V = 1\ndef v():\n    return V\n", "test_a.py": "import shop\n\ndef test_a():\n    assert list(range(60)) == list(range(1, 61)), 'is truncated here'\n\ndef test_b():\n    assert shop.v() == 1\n"},
			files{"shop.py": "V = 1\ndef v():\n    return 2\n"},
			false, map[string]wantRow{"test_a": old, "test_b": {"passed before", "entered v", testresult.CannotTell}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, command, tc.base)
			p.write(tc.edit)
			expectRows(t, p.compare(t, command), tc.clear, "", tc.want)
		})
	}
}

// The old run of an installed project would import the present code.
func TestReviewedEditableInstall(t *testing.T) {
	command := pytestCommand(t)
	for _, kind := range []string{"path", "finder", "child process"} {
		t.Run(kind, func(t *testing.T) {
			check := "import shop\n\ndef test_cost():\n    assert shop.cost() == 95\n"
			if kind == "child process" {
				check = "import subprocess, sys\n\ndef test_cost():\n    assert subprocess.check_output([sys.executable, '-c', 'import shop; print(shop.cost())']) == b'95\\n'\n"
			}
			p := newProject(t, command, files{"src/shop/__init__.py": "def cost():\n    return 95\n", "tests/test_shop.py": check})
			site := t.TempDir()
			body := "import sys\nsys.path.append(" + quotePython(filepath.Join(p.root, "src")) + ")\n"
			if kind == "finder" {
				body = "import importlib.util, os, sys\nMAPPING = {'shop': " + quotePython(filepath.Join(p.root, "src", "shop")) + "}\nclass Finder:\n    @classmethod\n    def find_spec(cls, name, path=None, target=None):\n        if name in MAPPING:\n            return importlib.util.spec_from_file_location(name, os.path.join(MAPPING[name], '__init__.py'), submodule_search_locations=[MAPPING[name]])\nsys.meta_path.append(Finder)\n"
			}
			// An editable install acts at the start of Python, before any test.
			for name, text := range map[string]string{"__editable___shop_finder.py": body, "sitecustomize.py": "import __editable___shop_finder\n"} {
				if err := os.WriteFile(filepath.Join(site, name), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PYTHONPATH", site)
			t.Setenv("PYTHONDONTWRITEBYTECODE", "1")
			p.write(files{"src/shop/__init__.py": "def cost():\n    return 85\n"})
			expectRows(t, p.compare(t, command), false, "", map[string]wantRow{"test_cost": {"passed before", "entered cost", testresult.CannotTell}})
		})
	}
}

func quotePython(text string) string {
	return "'" + strings.ReplaceAll(text, "'", "\\'") + "'"
}
