//go:build !windows

package challengerun

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/testresult"
)

func TestScriptHooks(t *testing.T) {
	const text = "beforeEach(async () => {\n  const a = `x ${f(')')} )`; // )\n  /* ) */ fail(\"\\\")\");\n});\ntest('one', () => {\n  fail();\n});\nt.after(() => fail());\nafterAll(broken(\n"
	directory := t.TempDir()
	if err := os.MkdirAll(filepath.Join(directory, "web", "node_modules"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "web", "a.test.ts"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	space := &workspace{directory: directory}
	for _, tc := range []struct {
		place string
		want  bool
	}{
		{"a.test.ts:3:11", true}, {"a.test.ts:1:1", true}, {"a.test.ts:6:3", false}, {"a.test.ts:8:15", true}, {"a.test.ts:9:10", false},
		{"web/a.test.ts:2:20", true}, {"gone.test.ts:3:11", false}, {"a.test.ts:900:1", false},
	} {
		for _, form := range []string{"Error: x\n    at Object.<anonymous> (%s)", "Error: x\n    at %s", " ❯ check %s"} {
			if got := space.inScriptHook(fmt.Sprintf(form, tc.place)); got != tc.want {
				t.Errorf("%s in %q: %v", tc.place, form, got)
			}
		}
	}
	if !space.inScriptHook("Error: x\n    at TestHook.run (node:internal/test_runner/test:1446:25)") {
		t.Error("a hook of node")
	}
}

// The stacks are what the runners print for a function without a place in a hook
// or in a test. One name means one failing test, two mean two equal failures.
func TestFunctionsOfScriptHooks(t *testing.T) {
	const tools = "exports.prepare = function () { throw new Error('x'); };\nexports.list = [() => { throw new Error('x'); }];\nexports.later = async () => { await 1; throw new Error('x'); };\nexports.use = () => { const start = async () => { throw new Error('x'); }; beforeAll(start); };\n"
	const prepare, list, later = "x\n\n      at Object.exports.prepare (tools.js:1:39)", "x\n\n      at Object.exports.list (tools.js:2:31)", "x\n\n      at Object.exports.later (tools.js:3:46)"
	const assertion = "error: expect(received).toBe(expected)\n\nExpected: 2\nReceived: 1"
	const none = "test('a', () => {}); test('b', () => {});"
	for _, tc := range []struct {
		name, tests, setup, diagnostic string
		alone, twice                   bool
	}{
		{"a member", "beforeAll(T.prepare); " + none, "", prepare, true, true},
		{"another name in the file", "const { prepare: up } = T; beforeEach(up); " + none, "", prepare, true, true},
		{"called by a hook", "beforeAll(() => T.later()); " + none, "", later, true, true},
		{"called by a hook and by a test", "beforeAll(() => T.later()); test('a', () => T.later()); test('b', () => T.later());", "", later, true, true},
		{"called by a hook, the place in the test", "beforeEach(T.prepare); test('a', () => { T.prepare(); });", "", prepare + "\n      at Object.<anonymous> (a.test.js:1:44)", false, false},
		{"without a name", "beforeAll(T.list[0]); " + none, "", "x\n      at <anonymous> (tools.js:2:31)", true, true},
		{"a hook in a helper", "T.use(); " + none, "", "x\n      at Object.start (tools.js:4:67)", true, true},
		{"a hook in a setup file", none, "beforeEach(require('./tools').prepare);\n", prepare, true, true},
		{"a hook of a package", none, "", list, false, true},
		{"an asserting constant", "const check = () => expect(1).toBe(2); beforeEach(check); " + none, "", assertion + "\n\n      at Object.toBe (a.test.js:1:31)", true, true},
		{"a callback", "function setup(done) { setTimeout(() => done(new Error('x')), 3); }\nbeforeAll(setup); " + none, "", "x\n\n      at Timeout._onTimeout (a.test.js:1:46)", true, true},
		{"typed", "const setup = async (n: number): Promise<void> => { throw new Error('x'); };\nbeforeEach<Context>(setup as any); " + none, "", "Error: x\n ❯ a.test.js:1:58", true, true},
		{"no stack", "beforeEach(() => {}); " + none, "", "Unknown Error: text", true, true},
		{"no stack and no hook", none, "", "Unknown Error: text", false, true},
		{"only an assertion in a hook", "beforeEach(() => expect(1).toBe(2)); " + none, "", assertion, true, true},
		{"a named assertion in a hook", "beforeEach(ready); " + none, "", assertion, false, true},
		{"in a group with a name of its own", "describeTests('g', () => { const up = () => { throw new Error('x'); }; beforeEach(up); " + none + " });", "", "x\n\n      at Object.up (a.test.js:1:57)", true, true},

		{"only an assertion", "beforeEach(() => { reset(); }); test('a', () => expect(1).toBe(2)); test('b', () => expect(1).toBe(2));", "", assertion, false, false},
		{"passed to a test", "afterEach(cleanup); test('a', T.prepare); test('b', T.prepare);", "", prepare, false, false},
		{"passed to a table", "afterEach(cleanup); test.each([[() => 1]])('a', T.prepare); test.each`n\n${1}`('b', T.prepare);", "", prepare, false, false},
		{"called by tests below a comment", "// Runs before (and after) each release.\ntest('a', () => T.later()); test('b', () => T.later());", "", later, false, false},
		{"made by a function that a hook calls", "beforeEach(() => { reset(make); }); const make = () => ({ get: async () => { await 1; throw new Error('x'); } }); test('a', () => make().get()); test('b', () => make().get());", "", "x\n\n      at Object.get (a.test.js:1:96)", false, false},
		{"called by tests", "beforeEach(() => { reset(); }); test('a', () => T.later()); test('b', () => T.later());", "", later, false, false},
		// The hook can have reached the same helper.
		{"called by tests beside a silent hook", "beforeAll(T.login); test('a', () => T.later()); test('b', () => T.later());", "", later, false, true},
		{"a table", "beforeEach(cleanup); test.each([[')'], [2]])('t %s', () => { throw new Error('x'); });", "", "x\n\n      at a.test.js:1:67", false, false},
		{"a condition before a table", "beforeEach(cleanup); test.skipIf(no).each([1])('t %s', () => { throw new Error('x'); });", "", "x\n\n      at a.test.js:1:70", false, false},
		{"a wrapper", "beforeEach(cleanup); dbTest('a', () => { throw new Error('x'); });", "", "x\n\n      at a.test.js:1:48", false, false},
		{"a pattern with a bracket", "beforeEach(() => { clean(/[/(]'/); }); test('a', () => { throw new Error('x'); });", "", "x\n\n      at a.test.js:1:64", false, false},
		{"made in a hook", "let c; beforeEach(() => { c = () => { throw new Error('x'); }; }); test('a', () => { c(); });", "", "x\n\n      at c (a.test.js:1:45)\n      at a.test.js:1:86", false, false},
	} {
		directory := t.TempDir()
		for name, body := range (files{"a.test.js": tc.tests, "tools.js": tools, "setup.js": tc.setup, "b.test.js": "beforeEach(prepare); beforeEach(later);\n"}) {
			if err := os.WriteFile(filepath.Join(directory, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for _, ids := range [][]string{{"a.test.js::a"}, {"a.test.js::a", "a.test.js::b"}} {
			report := testresult.Report{Cases: map[string]testresult.Case{"b.test.js::other": {State: testresult.Failed, Diagnostic: tc.diagnostic}}}
			for _, id := range ids {
				report.Cases[id] = testresult.Case{ID: id, State: testresult.Failed, Diagnostic: tc.diagnostic}
			}
			hooks := (&workspace{directory: directory}).scriptHooks(report)
			hooks = slices.DeleteFunc(hooks, func(id string) bool { return strings.HasPrefix(id, "b.") })
			slices.Sort(hooks)
			want := []string(nil)
			if len(ids) == 1 && tc.alone || len(ids) == 2 && tc.twice {
				want = ids
			}
			if !slices.Equal(hooks, want) {
				t.Errorf("%s: %q, want %q", tc.name, hooks, want)
			}
		}
	}
}

// What the runner itself says goes before every guess.
func TestCallersNamedByTheRunner(t *testing.T) {
	space := &workspace{directory: t.TempDir()}
	report := testresult.Report{Cases: map[string]testresult.Case{}}
	for name, caller := range map[string]testresult.Caller{"a": testresult.CalledByTest, "b": testresult.CalledByTest, "c": testresult.CalledByHook} {
		report.Cases[name] = testresult.Case{ID: name, State: testresult.Failed, Diagnostic: "Error: x", Caller: caller}
	}
	if hooks := space.scriptHooks(report); !slices.Equal(hooks, []string{"c"}) {
		t.Errorf("%q", hooks)
	}
}

func TestNamedHooksOfTheOtherRunners(t *testing.T) {
	packages := os.Getenv("RECONC_TEST_SCRIPT_RUNNERS")
	const hooks = "import * as T from './tools.mjs';\nbeforeEach(T.prepare);\ntest('first', () => {});\ntest('second', () => {});\n"
	const tests = "import * as T from './tools.mjs';\nbeforeEach(() => { T.reset(); });\ntest('value', () => T.equal(1, 2));\ntest('same value', () => T.equal(1, 2));\ntest('later', () => T.later());\n"
	for _, tc := range []struct{ command, program, module string }{
		{"bun test", "bun", "bun:test"}, {"node --test", "node", "node:test"}, {"node_modules/.bin/vitest run", "", "vitest"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			t.Parallel()
			if _, err := exec.LookPath(tc.program); tc.program != "" && err != nil {
				t.Skip(err)
			}
			if tc.program == "" && packages == "" {
				t.Skip("RECONC_TEST_SCRIPT_RUNNERS names no node_modules")
			}
			head := "import { test, beforeEach } from '" + tc.module + "';\n"
			p := newProject(t, tc.command, files{"price.mjs": "export const price = 1;\n", "package.json": "{\"private\":true}\n", ".gitignore": "node_modules\n",
				"tools.mjs":      "import assert from 'node:assert/strict';\nexport function prepare() { throw new Error('setup'); }\nexport const reset = () => {};\nexport const equal = (a, b) => { assert.equal(a, b); };\nexport const later = async () => { await 1; throw new Error('later'); };\n",
				"hooks.test.mjs": head + hooks, "old.test.mjs": head + tests})
			if packages != "" {
				if err := os.Symlink(packages, filepath.Join(p.root, "node_modules")); err != nil {
					t.Fatal(err)
				}
			}
			p.write(files{"price.mjs": "export const price = 2;\n"})
			gaps := strings.Join(p.compare(t, tc.command).Gaps, "\n")
			for _, name := range []string{"first", "second"} {
				if !strings.Contains(gaps, "hooks.test.mjs::"+name+": failed in a hook around the tests") {
					t.Errorf("%s is no hook: %s", name, gaps)
				}
			}
			if strings.Contains(gaps, "old.test.mjs") {
				t.Errorf("an old failure is a hook: %s", gaps)
			}
		})
	}
}
