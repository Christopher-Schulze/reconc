//go:build !windows

package challengerun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/testresult"
)

// Every way in which a failure can keep a later one from being seen.
func TestHiddenFailures(t *testing.T) {
	write := func(t *testing.T, all files) string {
		directory := t.TempDir()
		for name, body := range all {
			if err := os.WriteFile(filepath.Join(directory, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return directory
	}
	const several, first = "a failure can hide the later ones", "stop at the first failure"
	for _, tc := range []struct {
		command string
		all     files
		script  bool
		want    string
	}{
		{"go test ./...", nil, false, ""},
		{"go vet ./... && go test -failfast ./...", nil, false, ""},
		{"go test ./... && npx vitest run", nil, false, several},
		{"npm test", files{"package.json": `{"scripts":{"test":"jest"}}`}, true, ""},
		{"npm test", files{"package.json": `{"scripts":{"test":"npm run unit && npm run e2e","unit":"jest src","e2e":"node --test e2e/"}}`}, true, several},
		{"npm run ci", files{"package.json": `{"scripts":{"ci":"vitest run","postci":"jest"}}`}, true, several},
		{"make test", files{"Makefile": "test: lint\n\tgo test ./...\n\nlint:\n\tgo vet ./...\n"}, false, ""},
		{"make test", files{"Makefile": "test:\n\tgo test ./a\n\tgo test ./b\n"}, false, several},
		{"make check", files{"Makefile": "check: unit web\n\nunit:\n\tgo test ./...\nweb:\n\tnpx jest\n"}, false, several},
		{"make test", files{"Makefile": "test:\n\tgo test -failfast ./...\n"}, false, first},
		{"npx vitest run --bail 1", nil, true, first},
		{"npx vitest run --bail=0", nil, true, ""},
		{"npx vitest run", files{"vitest.config.ts": "export default { test: { bail: 1 } }"}, true, first},
		{"npx vitest run", files{"vitest.config.ts": "export default { test: { bail: 0 } }"}, true, ""},
	} {
		got := hiddenFailures(write(t, tc.all), tc.command, tc.script)
		if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
			t.Errorf("%s %v: %q, want %q", tc.command, tc.all, got, tc.want)
		}
	}
}

func TestInlineAssignmentsKeepReconcsOwn(t *testing.T) {
	for command, want := range map[string]string{
		"GOFLAGS=-mod=mod go test ./...":    `GOFLAGS="$GOFLAGS "-mod=mod go test ./...`,
		"PYTHONPATH=. pytest":               `PYTHONPATH="$PYTHONPATH:". pytest`,
		"A=1 PYTEST_ADDOPTS='-q -x' pytest": `A=1 PYTEST_ADDOPTS="$PYTEST_ADDOPTS "'-q -x' pytest`,
		"go test ./...":                     "go test ./...",
	} {
		if got := keepAssignments(command); got != want {
			t.Errorf("%s: %s", command, got)
		}
	}
}

func TestHuntedGoCases(t *testing.T) {
	const module = "module m.test\n\ngo 1.27\n"
	const cost, changed = "package main\n\nfunc main() { println(V()) }\nfunc V() int { return 1 }\n", "package main\n\nfunc main() { println(V()) }\nfunc V() int { return 2 }\n"
	const rootTest = "package main\n\nimport \"testing\"\n\nfunc TestRoot(t *testing.T) {}\n"
	const e2e = "package e2e\n\nimport (\n\t\"os/exec\"\n\t\"testing\"\n)\n\nfunc TestA(t *testing.T) {\n\tc := exec.Command(\"go\", \"run\", \".\")\n\tc.Dir = \"..\"\n\tc.Run()\n\tt.Error(\"old\")\n}\n\nfunc TestB(t *testing.T) { t.Error(\"old\") }\n"
	for _, command := range []string{"go test ./...", "go test -run 'TestA|TestB' ./...", "GOFLAGS=-mod=mod go test ./..."} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "go test ./...", files{"go.mod": module, "main.go": cost, "main_test.go": rootTest, "e2e/e2e_test.go": e2e})
			p.write(files{"main.go": changed})
			// A program that a test starts does not know its test. Only the run of
			// TestA alone shows it, and TestB could start it after TestA.
			expectRows(t, p.compare(t, command), false, "", map[string]wantRow{"TestA": {"", "entered V", testresult.Same}, "TestB": {"", "not clear by which test", testresult.Same}})
		})
	}
}

func TestHuntedPythonCases(t *testing.T) {
	command := pytestCommand(t)
	p := newProject(t, command, files{"shop.py": "def v():\n    return 1\n", "test_a.py": "import unittest, shop\n\nclass A(unittest.TestCase):\n    def test_many(self):\n        for n in range(3):\n            with self.subTest(n=n):\n                self.assertEqual(n, 0)\n    def test_value(self):\n        for n in range(2):\n            with self.subTest(n=n):\n                self.assertEqual(shop.v(), 1)\n"})
	p.write(files{"shop.py": "def v():\n    return 2\n"})
	want := map[string]wantRow{"A::test_many": {"", "not_seen", testresult.Same}, "A::test_value": {"passed before", "entered v", testresult.CannotTell}}
	for _, prefix := range []string{"", "PYTHONPATH=. ", "PYTEST_ADDOPTS=--tb=native "} {
		expectRows(t, p.compare(t, prefix+command), false, "", want)
	}
}

func TestHuntedScriptCases(t *testing.T) {
	packages := os.Getenv("RECONC_TEST_SCRIPT_RUNNERS")
	if packages == "" {
		t.Skip("RECONC_TEST_SCRIPT_RUNNERS names no node_modules")
	}
	const head = "import { test, expect } from 'vitest';\n"
	for _, tc := range []struct {
		name, command, gap string
		base, edit         files
		build              string
		want               map[string]wantRow
	}{
		{"built from the present code", "node_modules/.bin/vitest run", "", files{"src/p.js": "export const p = (n) => n + 1;\n", "a.test.js": head + "import { p } from './dist/p.js';\ntest('new', () => expect(p(1)).toBe(2));\n"},
			files{"src/p.js": "export const p = (n) => n + 3;\n"}, "mkdir -p dist && cp src/p.js dist/p.js", map[string]wantRow{"new": {"incomplete comparison: on the earlier revision: a.test.js: did not load", "", testresult.CannotTell}}},
		{"named project", "node_modules/.bin/vitest run", "", files{"p.js": "export const p = (n) => n + 1;\n", "a.test.js": head + "import { p } from './p.js';\ntest('old', () => { p(1); expect(1).toBe(2); });\n",
			"vitest.config.js": "export default { test: { projects: [{ test: { name: 'unit', include: ['*.test.js'] } }] } };\n"}, files{"p.js": "export const p = (n) => n + 3;\n"}, "", map[string]wantRow{"old": {"", "entered p", testresult.Same}}},
		{"concurrent tests", "node_modules/.bin/vitest run", "", files{"p.js": "export const p = (n) => n + 1;\n", "a.test.js": head + "import { p } from './p.js';\nconst wait = () => new Promise((r) => setTimeout(r, 20));\ntest.concurrent('one', async () => { await wait(); p(1); throw new Error('one'); });\ntest.concurrent('two', async () => { await wait(); throw new Error('two'); });\n"},
			files{"p.js": "export const p = (n) => n + 3;\n"}, "", map[string]wantRow{"one": {"", "does not say", testresult.Same}, "two": {"", "does not say", testresult.Same}}},
		{"coverage table", "npx jest --coverage", "", files{"p.cjs": "module.exports = (n) => n + 1;\n", "a.test.cjs": "test('old', () => expect(1).toBe(2));\ntest('x', () => { require('./p.cjs')(1); });\n", "jest.config.cjs": "module.exports = { testMatch: ['**/*.test.cjs'], coverageProvider: 'v8' };\n"},
			files{"p.cjs": "module.exports = (n) => n > 5 ? 3 : n + 3;\n"}, "", map[string]wantRow{"old": {"", "not_seen", testresult.Same}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.base["package.json"], tc.base[".gitignore"] = "{\"private\":true,\"type\":\"module\"}\n", "node_modules\ndist\ncoverage\n"
			p := newProject(t, tc.command, tc.base)
			if err := os.Symlink(packages, filepath.Join(p.root, "node_modules")); err != nil {
				t.Fatal(err)
			}
			p.write(tc.edit)
			if tc.build != "" {
				p.sh(tc.build)
			}
			report := p.compare(t, tc.command)
			gap := tc.gap
			if len(report.Gaps) > 0 && gap == "" {
				gap = report.Gaps[0]
			}
			clear := tc.name == "coverage table"
			expectRows(t, report, clear, gap, tc.want)
		})
	}
}
