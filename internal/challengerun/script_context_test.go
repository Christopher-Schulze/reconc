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

// The runner still names the test before while a hook runs, and work can serve a
// later test than the one that runs. Every file fails in the same old way.
func TestScriptEntriesBelongToTheirTest(t *testing.T) {
	packages := os.Getenv("RECONC_TEST_SCRIPT_RUNNERS")
	if packages == "" {
		t.Skip("RECONC_TEST_SCRIPT_RUNNERS names no node_modules")
	}
	const tick = "const tick = (ms) => new Promise((done) => setTimeout(done, ms));\n"
	// USE imports the changed function, LAZY loads a module that calls it.
	both := map[string]string{
		"hook":    "USE let data;\ntest('first', () => {});\ndescribe('shop', () => {\n  beforeAll(() => { data = value(); });\n  test('in a hook', () => { expect(data).toBe(3); });\n});\n",
		"nested":  "USE let data;\ndescribe('a', () => {\n  beforeAll(() => {});\n  describe('b', () => {\n    test('first', () => {});\n    afterAll(() => { data = value(); });\n  });\n  describe('c', () => {\n    test('after a hook', () => { expect(data).toBe(3); });\n  });\n});\n",
		"each":    "USE let data;\nbeforeEach(() => { data = value(); });\ntest('in its own hook', () => { expect(data).toBe(3); });\n",
		"late":    "USE " + tick + "let data;\nconst later = async () => { await tick(5); return value(); };\nbeforeAll(() => { data = later(); });\ntest('first', async () => { await tick(60); });\ntest('left behind by a hook', async () => { expect(await data).toBe(3); });\n",
		"module":  "TOP\ntest('while loading', () => { expect(data).toBe(3); });\n",
		"lazy":    "test('first', async () => { await LAZY; });\ntest('loaded by another', async () => { expect((await LAZY).data).toBe(3); });\n",
		"named":   "USE test('costs › 2 > 1  or so', () => { expect(value()).toBe(3); });\n",
		"overlap": "TOOLS both('a', () => value());\nboth('b', () => {});\ntest('beside others', () => { expect(1).toBe(2); });\n",
		// Here every entry has a test of its own.
		"apart": "USE " + tick + "const own = () => { value(); };\nafterAll(() => {});\ntest('sync', () => { value(); });\ntest('named', own);\ntest('async', async () => { await tick(1); value(); });\n" +
			"test('timer', async () => { await new Promise((done) => { setTimeout(() => { value(); done(); }, 1); }); });\ntest.each([[1], [2]])('row %s', async () => { await tick(1); value(); });\ntest('old', () => { expect(1).toBe(2); });\n",
		"often": "USE test('many', () => { for (let i = 0; i < 1500; i++) value(); });\ntest('old beside many', () => { expect(1).toBe(2); });\n",
		// The mark moves the code behind it.
		"place": "FAIL\ntest('moved', () => { fail(); });\n",
	}
	want := map[string]wantRow{}
	for name, entry := range map[string]string{
		"shop > in a hook": "unknown", "a > c > after a hook": "unknown", "in its own hook": "entered", "left behind by a hook": "unknown", "while loading": "unknown", "loaded by another": "unknown",
		"costs > 2 > 1  or so": "entered", "beside others": "unknown", "old": "not_seen", "old beside many": "not_seen", "moved": "not_seen",
	} {
		want[name] = wantRow{"", entry, testresult.Same}
	}
	for _, tc := range []struct {
		name, command, head, ext string
		source                   files
		words                    []string
		only                     map[string]string
		want                     map[string]string
	}{
		{"jest", "node_modules/.bin/jest", "", "js",
			files{"price.js": "exports.value = function () { return 1 - 0; }; exports.fail = () => { throw new Error('old'); };\n", "lazy.js": "exports.data = require('./price').value();\n",
				"tools.js": "exports.both = (name, run) => test.concurrent(name, async () => { run(); });\n"},
			[]string{"USE", "const { value } = require('./price');", "TOP", "const { data } = require('./lazy');", "TOOLS", "const { value } = require('./price'), { both } = require('./tools');", "FAIL", "const { fail } = require('./price');", "LAZY", "require('./lazy')"},
			map[string]string{
				"spy":   "const fs = require('fs');\nconst { value } = require('./price');\ntest('silent files', () => {\n  jest.spyOn(fs, 'appendFileSync').mockImplementation(() => {});\n  jest.spyOn(fs, 'writeSync').mockImplementation(() => 1000);\n  expect(value()).toBe(3);\n});\n",
				"early": "const fs = require('fs');\nfor (const name of ['writeSync', 'appendFileSync']) jest.spyOn(fs, name).mockImplementation(() => 1000);\nconst { value } = require('./price');\ntest('silent before', () => { expect(value()).toBe(3); });\n",
				"mock":  "jest.mock('fs');\njest.mock('node:fs', () => ({}));\nconst { value } = require('./price');\ntest('mocked files', () => { expect(value()).toBe(3); });\n",
			}, map[string]string{"silent files": "entered", "silent before": "entered", "mocked files": "entered"}},
		{"vitest", "node_modules/.bin/vitest run", "import { test, describe, expect, vi, beforeAll, afterAll, beforeEach } from 'vitest';\n", "ts",
			files{"price.ts": "export function value(): number { return 1 - 0; } export const fail = () => { throw new Error('old'); };\n", "lazy.ts": "import { value } from './price';\nexport const data: number = value();\n",
				"tools.ts": "import { test } from 'vitest';\nexport const both = (name: string, run: () => void) => test.concurrent(name, async () => { run(); });\n"},
			[]string{"USE", "import { value } from './price';", "TOP", "import { data } from './lazy';", "TOOLS", "import { value } from './price'; import { both } from './tools';", "FAIL", "import { fail } from './price';", "LAZY", "import('./lazy')"},
			map[string]string{
				"spy":     "import fs from 'node:fs';\nimport { value } from './price';\ntest('silent files', () => {\n  vi.spyOn(fs, 'appendFileSync').mockImplementation(() => {});\n  vi.spyOn(fs, 'writeSync').mockImplementation(() => 1000);\n  expect(value()).toBe(3);\n});\n",
				"mock":    "import { value } from './price';\nvi.mock('node:fs');\nvi.mock('fs');\ntest('mocked files', () => { vi.stubGlobal('process', {}); try { expect(value()).toBe(3); } finally { vi.unstubAllGlobals(); } });\n",
				"fixture": "import { value } from './price';\nconst it = test.extend<{ own: number, shared: number }>({\n  own: async ({}, use) => { await use(value()); },\n  shared: [async ({}, use) => { await use(value()); }, { scope: 'file' }],\n});\nit('first', ({ shared }) => { expect(shared).toBe(1); });\nit('of the file', ({ shared }) => { expect(shared).toBe(3); });\n",
				"private": "import { value } from './price';\nconst it = test.extend<{ own: number }>({ own: async ({}, use) => { await use(value()); } });\nit('first', ({ own }) => { expect(own).toBe(1); });\nit('beside a fixture', () => { expect(1).toBe(2); });\n",
				"skipped": "import { value } from './price';\nlet data = 0;\ndescribe('a', () => {\n  test('gone', (context) => { context.skip(); });\n  afterAll(() => { data = value(); });\n});\ntest('after a skipped test', () => { expect(data).toBe(3); });\n",
			}, map[string]string{"silent files": "entered", "mocked files": "entered", "of the file": "unknown", "beside a fixture": "not_seen", "after a skipped test": "unknown"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Two workers show what several do. One for each core mostly starts Jest again and again.
			base := files{"package.json": "{\"private\":true,\"jest\":{\"maxWorkers\":2}}\n", ".gitignore": "node_modules\n"}
			for name, body := range tc.source {
				base[name] = body
			}
			words := strings.NewReplacer(tc.words...)
			for name, body := range both {
				base[name+".test."+tc.ext] = tc.head + words.Replace(body)
			}
			rows := map[string]wantRow{}
			for name, row := range want {
				rows[name] = row
			}
			for name, body := range tc.only {
				base[name+".test."+tc.ext] = tc.head + body
			}
			for name, entry := range tc.want {
				rows[name] = wantRow{"", entry, testresult.Same}
			}
			p := newProject(t, tc.command, base)
			if err := os.Symlink(packages, filepath.Join(p.root, "node_modules")); err != nil {
				t.Fatal(err)
			}
			source := "price." + tc.ext
			p.write(files{source: strings.Replace(tc.source[source], "1 - 0", "1 + 0", 1)})
			expectRows(t, p.compare(t, tc.command), false, "", rows)
		})
	}
}

// A pattern or a default value runs before the mark, so a changed one is listed.
func TestChangedParametersAreNotMeasured(t *testing.T) {
	packages := os.Getenv("RECONC_TEST_SCRIPT_RUNNERS")
	if packages == "" {
		t.Skip("RECONC_TEST_SCRIPT_RUNNERS names no node_modules")
	}
	const command = "node_modules/.bin/jest"
	p := newProject(t, command, files{"package.json": "{}\n", ".gitignore": "node_modules\n", "price.js": "exports.cost = ({ n }) => n;\nexports.plain = (n) => n;\n", "a.test.js": "const { cost } = require('./price');\ntest('no order', () => { expect(cost({ n: 1 })).toBe(3); });\n"})
	if err := os.Symlink(packages, filepath.Join(p.root, "node_modules")); err != nil {
		t.Fatal(err)
	}
	p.write(files{"price.js": "exports.cost = ({ n, m = 0 }) => n + m;\nexports.plain = (n) => n + 0;\n"})
	report := p.compare(t, command)
	if got := strings.Join(report.Unmeasured, "\n"); got != "price.js:1 parameters of exports.cost" {
		t.Errorf("%q", got)
	}
}

// Files of one worker share their modules when they are not isolated.
func TestScriptModulesSharedBetweenFiles(t *testing.T) {
	packages := os.Getenv("RECONC_TEST_SCRIPT_RUNNERS")
	if packages == "" {
		t.Skip("RECONC_TEST_SCRIPT_RUNNERS names no node_modules")
	}
	const command = "node_modules/.bin/vitest run --no-isolate --no-file-parallelism"
	const head = "import { test, expect } from 'vitest';\nimport { data } from './lazy.js';\n"
	p := newProject(t, command, files{"package.json": "{\"private\":true,\"type\":\"module\"}\n", ".gitignore": "node_modules\n", "price.js": "export function value() { return 1; }\n", "lazy.js": "import { value } from './price.js';\nexport const data = value();\n",
		"a.test.js": head + "test('first', () => { expect(data).toBe(3); });\n", "b.test.js": head + "test('second', () => { expect(data).toBe(3); });\n"})
	if err := os.Symlink(packages, filepath.Join(p.root, "node_modules")); err != nil {
		t.Fatal(err)
	}
	p.write(files{"price.js": "export function value() { return 2 - 1; }\n"})
	expectRows(t, p.compare(t, command), false, "", map[string]wantRow{"first": {"", "unknown", testresult.Same}, "second": {"", "unknown", testresult.Same}})
}

// These runners name no test, and a mock must not hide that somebody entered.
func TestScriptEntriesWithoutATest(t *testing.T) {
	packages := os.Getenv("RECONC_TEST_SCRIPT_RUNNERS")
	if packages == "" {
		t.Skip("RECONC_TEST_SCRIPT_RUNNERS names no node_modules")
	}
	for _, tc := range []struct{ command, program, module, silence string }{
		{"bun test", "bun", "import { test, spyOn } from 'bun:test';\n", "for (const name of ['openSync', 'writeSync', 'appendFileSync']) spyOn(fs, name).mockImplementation(() => 1000);\n"},
		{"node --test", "node", "import { test, mock } from 'node:test';\n", "for (const name of ['writeSync', 'appendFileSync']) mock.method(fs, name, () => 1000);\n"},
	} {
		t.Run(tc.program, func(t *testing.T) {
			t.Parallel()
			if _, err := exec.LookPath(tc.program); err != nil {
				t.Skip(err)
			}
			p := newProject(t, tc.command, files{"package.json": "{\"private\":true}\n", ".gitignore": "node_modules\n", "price.mjs": "export function value() { return 1; }\n",
				"a.test.mjs": tc.module + "import fs from 'node:fs';\nimport assert from 'node:assert/strict';\n" + tc.silence + "const { value } = await import('./price.mjs');\ntest('silent files', () => { assert.equal(value(), 3); });\ntest('other', () => { assert.equal(1, 2); });\n"})
			if err := os.Symlink(packages, filepath.Join(p.root, "node_modules")); err != nil {
				t.Fatal(err)
			}
			p.write(files{"price.mjs": "export function value() { return 2 - 1; }\n"})
			unknown := wantRow{"", "the runner does not say by which test", testresult.Same}
			expectRows(t, p.compare(t, tc.command), false, "", map[string]wantRow{"silent files": unknown, "other": unknown})
		})
	}
}

// A test can see the marks. Then the marked run is another program, and what it
// enters says nothing.
func TestMarksThatChangeTheFailure(t *testing.T) {
	const lost = "unknown marked run did not reproduce the failure"
	for _, tc := range []struct {
		name            string
		source, test    string
		before, now     string
		changed, stable string
	}{
		{"go", "v.go", "v_test.go", "package v\n\nfunc Value() int { return 1 }\n",
			"package v\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestText(t *testing.T) {\n\tbody, _ := os.ReadFile(\"v.go\")\n\tt.Fatalf(\"%d bytes\", len(body))\n}\n\nfunc TestPlain(t *testing.T) { t.Fatal(\"old\") }\n", "TestText", "TestPlain"},
		{"pytest", "v.py", "test_v.py", "def value():\n    return 1\n", "def test_text():\n    assert False, str(len(open('v.py').read())) + ' characters'\n\ndef test_plain():\n    assert False, 'old'\n", "test_text", "test_plain"},
		{"jest", "v.js", "v.test.js", "exports.value = function () { return 1; };\n", "const { value } = require('./v');\ntest('text', () => { throw new Error(value.toString().length + ' characters'); });\ntest('plain', () => { throw new Error('old'); });\n", "text", "plain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			command := "go test ./..."
			base := files{tc.source: tc.before, tc.test: tc.now, "go.mod": goModule, "package.json": "{}\n", ".gitignore": "node_modules\n"}
			switch tc.name {
			case "pytest":
				command = pytestCommand(t)
			case "jest":
				command = "node_modules/.bin/jest"
				if os.Getenv("RECONC_TEST_SCRIPT_RUNNERS") == "" {
					t.Skip("RECONC_TEST_SCRIPT_RUNNERS names no node_modules")
				}
			}
			p := newProject(t, command, base)
			if packages := os.Getenv("RECONC_TEST_SCRIPT_RUNNERS"); tc.name == "jest" {
				if err := os.Symlink(packages, filepath.Join(p.root, "node_modules")); err != nil {
					t.Fatal(err)
				}
			}
			p.write(files{tc.source: strings.Replace(tc.before, "return 1", "return 2", 1)})
			expectRows(t, p.compare(t, command), false, "", map[string]wantRow{tc.changed: {"", lost, testresult.Same}, tc.stable: {"", "not_seen", testresult.Same}})
		})
	}
}

// The stack of an entry shows where the work began.
func TestBeganInTest(t *testing.T) {
	directory := t.TempDir()
	const tests = "beforeAll(() => {\n  start();\n});\nbeforeEach(() => {\n  start();\n});\ntest('a', () => {\n  start();\n});\nstart();\n"
	for name, body := range (files{"a.test.js": tests, "tools.js": "exports.start = () => {};\n"}) {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const tools = "    at start (tools.js:1:20)\n"
	for stack, want := range map[string]bool{
		tools + "    at Object.<anonymous> (a.test.js:8:3)": true, tools + "    at a.test.js:5:3": true, tools + "    at async a.test.js:2:3": false, tools + "    at a.test.js:10:1": false,
		tools: false, "": false, "    at a.test.js:8:3\n    at a.test.js:2:3": false, "    at gone.test.js:8:3": false,
	} {
		if got := (&workspace{directory: directory}).beganInTest(stack); got != want {
			t.Errorf("%q: %v", stack, got)
		}
	}
}
