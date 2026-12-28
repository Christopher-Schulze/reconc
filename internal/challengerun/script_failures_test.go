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

// One small project per runner: an old failure, an old one that enters the
// change, a regression, and two texts with the same first line.
func TestScriptFailures(t *testing.T) {
	packages := os.Getenv("RECONC_TEST_SCRIPT_RUNNERS")
	const shop = "%sfunction price(n) { return n > 100 ? n - 10 : n; }\n%sconst twice = (n) => n * 2;\n%sfunction idle() { return 0; }\n"
	const body = `describe('shop', () => {
  test('old', () => { expect('a').toBe('b'); });
  test('enters', () => { price(1); expect('a').toBe('c'); });
  test('regression', () => { expect(price(100)).toBe(100); });
  test('later line', () => { expect({ a: 1, b: twice(2) }).toEqual({ a: 0, b: 9 }); });
  test('fine', () => { expect(price(1)).toBe(1); });
});
`
	const unknown = "the runner does not say by which test"
	for _, tc := range []struct {
		name, command, program, head, export, file, extra string
		attributed                                        bool
	}{
		{"vitest", "npx vitest run", "", "import { describe, test, expect } from 'vitest';\nimport { price, twice } from '../shop.mjs';\n", "export ", "test/shop.test.mjs", "", true},
		{"jest", "npm test", "", "const { price, twice } = require('../shop.js');\n", "", "test/shop.test.js", "module.exports = { price, twice, idle };\n", true},
		{"bun", "bun test", "bun", "import { describe, test, expect } from 'bun:test';\nimport { price, twice } from '../shop.mjs';\n", "export ", "test/shop.test.mjs", "", false},
		{"node", "node --test", "node", "import { describe, test } from 'node:test';\nimport assert from 'node:assert/strict';\nimport { price, twice } from '../shop.mjs';\nconst expect = (got) => ({ toBe: (want) => assert.equal(got, want), toEqual: (want) => assert.deepEqual(got, want) });\n", "export ", "test/shop.test.mjs", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if packages == "" {
				t.Skip("RECONC_TEST_SCRIPT_RUNNERS names no node_modules; see scripts/tests/fetch-script-runners.sh")
			}
			if tc.program != "" {
				if _, err := exec.LookPath(tc.program); err != nil {
					t.Skip(err)
				}
			}
			source := "shop.mjs"
			if tc.export == "" {
				source = "shop.js"
			}
			text := strings.ReplaceAll(shop, "%s", tc.export) + tc.extra
			p := newProject(t, tc.command, files{source: text, tc.file: tc.head + body, "package.json": "{\"private\":true,\"scripts\":{\"test\":\"jest\"}}\n", ".gitignore": "node_modules\n"})
			if err := os.Symlink(packages, filepath.Join(p.root, "node_modules")); err != nil {
				t.Fatal(err)
			}
			p.write(files{source: strings.NewReplacer("n > 100", "n >= 100", "n * 2", "n * 3").Replace(text)})
			enters, both := "entered price shop", "entered twice shop"
			if !tc.attributed {
				// These runners do not say which test runs.
				enters, both = unknown, unknown
			}
			expectRows(t, p.compare(t, tc.command), false, "", map[string]wantRow{
				"shop > old": {"", map[bool]string{true: "not_seen", false: unknown}[tc.attributed], testresult.Same}, "shop > enters": {"", enters, testresult.Same},
				"shop > regression": {"did not fail before", enters, testresult.CannotTell}, "shop > later line": {"different failure", both, testresult.Different},
			})
			// Without an entry every runner gives the full answer.
			p.write(files{source: strings.Replace(text, "return 0", "return 1", 1)})
			report := p.compare(t, tc.command)
			if !report.Clear() || len(report.Tests) != 3 && len(report.Tests) != 4 {
				t.Errorf("%+v", report)
			}
		})
	}
}

func TestScriptFailuresOutsideOfATest(t *testing.T) {
	if _, err := exec.LookPath("bun"); err != nil {
		t.Skip(err)
	}
	p := newProject(t, "bun test", files{"a.test.js": "import { test, expect } from 'bun:test';\ntest('old', () => { expect(1).toBe(2); });\n", "package.json": "{}\n"})
	p.write(files{"b.test.js": "import './missing.js';\n"})
	report := p.compare(t, "bun test")
	if report.Clear() || !strings.Contains(strings.Join(report.Gaps, "\n"), "an error outside of a test") {
		t.Fatalf("%+v", report)
	}
}

// Every shape of a function carries its mark and still works.
func TestScriptEntryShapes(t *testing.T) {
	packages := os.Getenv("RECONC_TEST_SCRIPT_RUNNERS")
	if packages == "" {
		t.Skip("RECONC_TEST_SCRIPT_RUNNERS names no node_modules")
	}
	const old = `"use strict";
import { basename } from "node:path";
export const LIMIT: number = 1;
export const pair = (n: number) => ({ n, v: 1 });
export async function* stream() { yield 1; }
export function strict() { "use client"; return 1; }
export class Base { constructor(readonly n = 1) {} }
export class Cart extends Base {
  constructor() { super(1); }
  get size() { return 1; }
  static make = () => new Cart();
  deep = { inner(n: number) { return n + 1; } };
}
export default function (name: string) { return basename(name) + 1; }
export function idle() { return 1; }
`
	fresh := strings.NewReplacer("v: 1", "v: 2", "yield 1", "yield 2", "return 1; }\nexport class Base", "return 2; }\nexport class Base", "super(1)", "super(2)",
		"size() { return 1", "size() { return 2", "n + 1", "n + 2", ") + 1", ") + 2", "LIMIT: number = 1", "LIMIT: number = 2").Replace(old)
	const tests = `import { test, expect } from 'vitest';
import run, { pair, stream, strict, Cart, idle } from '../shop';
const fail = (got: unknown) => { throw new Error('broken ' + (got === undefined)); };
test('pair', () => fail(pair(1)));
test('stream', async () => { for await (const n of stream()) fail(n); });
test('strict', () => fail(strict()));
test('cart', () => fail(Cart.make()));
test('size', () => fail(Object.getOwnPropertyDescriptor(Cart.prototype, 'size')!.get!.call({})));
test('deep', () => fail(new Cart().deep.inner(1)));
test('default', () => fail(run('/a/b')));
test('idle', () => fail(idle()));
`
	p := newProject(t, "npx vitest run", files{"shop.ts": old, "test/shop.test.ts": tests, "package.json": "{\"private\":true}\n", ".gitignore": "node_modules\n"})
	if err := os.Symlink(packages, filepath.Join(p.root, "node_modules")); err != nil {
		t.Fatal(err)
	}
	p.write(files{"shop.ts": fresh})
	report := p.compare(t, "npx vitest run")
	want := map[string]string{"pair": "entered pair", "stream": "entered stream", "strict": "entered strict", "cart": "entered Cart.constructor", "size": "entered get Cart.size",
		"deep": "entered Cart.constructor shop.ts:9, Cart.deep.inner", "default": "entered default", "idle": "not_seen"}
	for _, row := range report.Tests {
		_, name, _ := strings.Cut(row.ID, "::")
		if row.Match != testresult.Same || !strings.HasPrefix(row.Entry+" "+row.Observation, want[name]) {
			t.Errorf("%s: %s %s %s", name, row.Match, row.Entry, row.Observation)
		}
		delete(want, name)
	}
	if len(want) != 0 || !strings.Contains(strings.Join(report.Unmeasured, "\n"), "shop.ts:3 export const LIMIT") {
		t.Errorf("missing %v, unmeasured %q, gaps %q", want, report.Unmeasured, report.Gaps)
	}
}
