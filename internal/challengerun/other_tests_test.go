//go:build !windows

package challengerun

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/testresult"
)

// A failing test that needs what another one left behind says nothing about the
// changed function until it fails alone in the same way.
func TestEntriesThroughOtherTests(t *testing.T) {
	const code = "package v\n\nvar State, Ready = 0, false\n\nfunc Load() { State = 3 }\n"
	head := "package v\n\nimport \"testing\"\n\n"
	for _, tc := range []struct {
		name, tests string
		clear       bool
		want        map[string]wantRow
	}{
		{"another message alone", "func TestA(t *testing.T) { Load() }\n\nfunc TestB(t *testing.T) {\n\tif State == 0 {\n\t\tt.Fatal(\"not loaded\")\n\t}\n\tt.Fatal(\"bad state\")\n}\n", false,
			map[string]wantRow{"TestB": {"fails with another message when it runs alone", "unknown Load", testresult.Same}}},
		{"the same failure alone", "func TestA(t *testing.T) { Load() }\n\nfunc TestB(t *testing.T) { t.Fatal(\"old\") }\n", true,
			map[string]wantRow{"TestB": {"", "not_seen", testresult.Same}}},
		{"a named function of a subtest", "func check(t *testing.T) {\n\tif Ready {\n\t\tLoad()\n\t}\n\tt.Fatal(\"old\")\n}\n\nfunc TestA(t *testing.T) { Ready = true }\n\nfunc TestB(t *testing.T) { t.Run(\"x\", check) }\n", false,
			map[string]wantRow{"TestB/x": {"", "unknown Load", testresult.Same}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": code, "v_test.go": head + tc.tests})
			p.write(files{"v.go": strings.Replace(code, "= 3", "= 4", 1)})
			expectRows(t, p.compare(t, "go test ./..."), tc.clear, "", tc.want)
		})
	}
	t.Run("a file that pytest loads", func(t *testing.T) {
		t.Parallel()
		command := pytestCommand(t)
		p := newProject(t, command, files{"shop.py": "def price():\n    return 1\n", "test_a.py": "import shop\n\nX = shop.price()\n\ndef test_a():\n    assert X\n\ndef test_own():\n    assert False, 'a'\n", "test_b.py": "def test_b():\n    assert False, 'b'\n"})
		p.write(files{"shop.py": "def price():\n    return 2\n"})
		expectRows(t, p.compare(t, command), false, "", map[string]wantRow{
			"test_b":   {"", "unknown price", testresult.Same},
			"test_own": {"", "entered price", testresult.Same}})
	})
}

// The earlier revision runs with the packages that are installed now.
func TestChangedPackagesLeaveTheComparisonOpen(t *testing.T) {
	bun := func(t *testing.T) string {
		if _, err := exec.LookPath("bun"); err != nil {
			t.Skip("bun is not installed")
		}
		return "bun test"
	}
	const manifest = "{\"type\":\"module\",\"version\":\"1\",\"dependencies\":{\"dep\":\"1.0.0\"}}\n"
	const test = "import { expect, test } from 'bun:test'\nimport { rate } from 'dep'\n\ntest('rate', () => { expect(rate()).toBe(1) })\n"
	for _, tc := range []struct {
		name, path, old, now string
		reason               string
	}{
		{"another version", "package.json", manifest, strings.Replace(manifest, "1.0.0", "2.0.0", 1), "package.json may ask for other packages now, and the earlier run had only the installed ones"},
		{"another field", "package.json", manifest, strings.Replace(manifest, "\"version\":\"1\"", "\"version\":\"2\"", 1), ""},
		{"a lock file", "bun.lock", "{}\n", "{ }\n", "bun.lock may ask for other packages now, and the earlier run had only the installed ones"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			command := bun(t)
			base := files{"package.json": manifest, ".gitignore": "node_modules\n", "a.test.js": test, "code.js": "export const one = () => 1\n"}
			base[tc.path] = tc.old
			p := newProject(t, command, base)
			p.write(files{"node_modules/dep/package.json": "{\"name\":\"dep\",\"type\":\"module\",\"main\":\"i.js\"}\n", "node_modules/dep/i.js": "export const rate = () => 5\n", tc.path: tc.now})
			match := testresult.Same
			if tc.reason != "" {
				match = testresult.CannotTell
			}
			expectRows(t, p.compare(t, command), false, "", map[string]wantRow{"rate": {tc.reason, "unknown", match}})
		})
	}
	for _, tc := range []struct {
		path, old, now string
		want           bool
	}{
		{"pyproject.toml", "[project]\nname = 'a'\nversion = '1'\ndependencies = ['x']\n", "[project]\nname = 'a'\nversion = '2'\ndependencies = ['x']\n", false},
		{"pyproject.toml", "[project]\ndependencies = ['x==1']\n", "[project]\ndependencies = ['x==2']\n", true},
		{"pyproject.toml", "[tool.poetry.group.dev.dependencies]\nx = '1'\n", "[tool.poetry.group.dev.dependencies]\nx = '2'\n", true},
		{"pyproject.toml", "[tool.ruff]\nline-length = 80\n", "[tool.ruff]\nline-length = 90\n", false},
		{"sub/requirements-dev.txt", "x==1\n", "x==2\n", true},
		{"requirements/dev.txt", "x==1\n", "x==2\n", true},
		{"environment-dev.yaml", "dependencies: [x=1]\n", "dependencies: [x=2]\n", true},
		{"setup.cfg", "[flake8]\nmax-line-length = 80\n\n[options]\ninstall_requires =\n    x\n", "[flake8]\nmax-line-length = 90\n\n[options]\ninstall_requires =\n    x\n", false},
		{"setup.cfg", "[options.extras_require]\ntest = x\n", "[options.extras_require]\ntest = y\n", true},
		{"docs/requirements.md", "x\n", "y\n", false},
		{"notes.txt", "x\n", "y\n", false},
	} {
		p := newProject(t, "pytest", files{tc.path: tc.old})
		p.write(files{tc.path: tc.now})
		c := comparison{checkout: p.root, report: &FailureReport{Command: "pytest", Base: "HEAD"}}
		if got := c.changesDependencies(t.Context(), changedFile{path: tc.path, inBase: true}); got != tc.want {
			t.Errorf("%s: %q -> %q changes packages %t, want %t", tc.path, tc.old, tc.now, got, tc.want)
		}
	}
}

func TestMovedFileListsNoDeletedFunction(t *testing.T) {
	const code = "package v\n\nfunc Load() int { return 3 }\n\nfunc Gone() {}\n"
	p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": code, "v_test.go": "package v\n\nimport \"testing\"\n\nfunc TestOld(t *testing.T) { t.Fatal(\"old\") }\n"})
	p.write(files{"store.go": strings.Replace(code, "\nfunc Gone() {}\n", "", 1)})
	if err := os.Remove(filepath.Join(p.root, "v.go")); err != nil {
		t.Fatal(err)
	}
	report := p.compare(t, "go test ./...")
	text := strings.Join(report.Unmeasured, "\n")
	if strings.Contains(text, "Load") || !strings.Contains(text, "deleted Gone") {
		t.Errorf("not measured: %v", report.Unmeasured)
	}
}
