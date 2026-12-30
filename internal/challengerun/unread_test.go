//go:build !windows

package challengerun

import (
	"os/exec"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/challenge"
)

// Every line that starts with a mark of its own is read by no running program. The
// mark is no part of the file.
func TestUnreadLines(t *testing.T) {
	const mark = "~"
	for name, text := range map[string]string{
		"docstrings.py": `~"""Module."""
import os
~'one line'  # noted

class Fee:
~    r"""Raw \""" end
~    second
~
~    # no comment
~    """
    note = """a value
    of two lines"""
~    "of the attribute"

    def cap(self, text="""x"""):
~        '''Doc.'''
        return """not
        a docstring"""

    def f(self):
        f"""{os.remove("a")}"""
        b"""bytes"""
        """a""".strip()
        """a""" + "b"
        call(
            """inside
            """
        )
        x = \
            """continued"""
~        u"""last"""
`,
		"imports.py": `from typing import TYPE_CHECKING
import typing as t

~if TYPE_CHECKING:
~    from a import (
~        B,
~    )
~
~    import c
else:
    B = None
~if t.TYPE_CHECKING:  # for mypy
~    import d

def f():
~    if t.TYPE_CHECKING:
~        x: int
    return 1
if not TYPE_CHECKING:
    import e
text = """
if TYPE_CHECKING:
    pass
"""
`,
		"stub.pyi": "~def f() -> int: ...\n",
		"a.d.ts":   "~export declare const a: number\n",
		"types.ts": `~import type { A } from './a'
~import type B from './b'
~import type * as D from './d'
import { type E, f } from './e'
import type from './type'
import typescript from './typescript'
~export type {
~  A,
~} from './a'
~export type * from './g'

~interface Price {
~  cents: number // }
~  unit: '}' | "{"
~}
~export interface Box<T extends { a: 1 }> extends Array<
~  T
~> {
~  (value: T): () => void
~}
~type Unit = 'a' | 'b'
~type Long =
~  | 'a'
~
~  | 'b';
~type Pick<T> = T extends string
~  ? { a: T }
~  : // nothing
~    never
~export type Map<
~  K,
~  V,
~> = { [one in K as one extends 'a' ? 'b' : one]: V }
~type Call = (a: string) =>
~  void
~declare global {
~  var x: number
~}
~export declare function g(
~  a: string,
~): void
~declare const h: number;
export const a = 1
export enum Kind { A }
export class Fee { type = 1 }
type = 5
type
const text = ` + "`" + `
interface NoType {
}
` + "`" + `
const all = [
type < 3,
]
export default interface
function run(): void {
  type Inner = string
}
~export default interface Last {}
`,
		"ends.ts": `~type From = typeof Array.from
export const a = 1
~type Kind = Node.type

run()
~type In = $in
const b = 1
~type Is = typeof Object.is
~
~  | 'a'
const c = 1
~type Unit =
~  /** one */
~  | { a: 1 }
~  /* two
~     lines */
~  | 'b' // three
~  /* four */ | 'c'
/** of the function */
function run() {}
~export type { A } from
~  './a'
const d = 1
~type Source = A
from([1]).subscribe(run)
~type Guard = B
is(run)
~export type { B }
~from './b'
`,
		"lists.ts": `~import { type A } from './a'
~import { type A as B, type C, } from './a'
~export { type A } from './a'
~import {
~  type A,
~  type B as C,
~} from './a';
import {
  one,
~  type A,
~  type B, type C as D
} from './a'
import { type as x } from './a'
import { type } from './a'
import {
  type as x,
} from './a'
import {} from './a'
import { type A, one } from './a'
import { type A } from './a'; run()
const list = {
  type
}
`,
		"strings.ts": "const a = /[`/]/.test(b)\n~type A = 1\n// one ` only\n~type B = 1\n/* ` */ const c = 4 / 2 // `\n~type C = 1\nconst d = '`' + \"it's `\"\n~type D = 1\n" +
			"const e = `${f(`\ntype E = 1\n`, { g: '}' })}\ntype F = 1\n\\`\ntype G = 1\n`\n~type H = 1\nconst h = [1].map((one) => /`/.exec(one))\n~type I = 1\nconst i = b ? 1 / 2 : `\ntype J = 1 / 2`\n~type K = 1\n",
		"templates.ts": "~type A = `a\n~  ${string}\n~`\nexport const a = 1\n~type B = `a\n~`\n~  | 'b'\nconst b = 1\n~type C = `a\n~`;\nconst c = 1\n" +
			"~type D = { a: `a\n~` }\nrun()\n~type E =\n~  `a\n~  b`\nrun()\n",
		"expressions.ts": "if (a) /`/.test(b)\n~type A = 1\nwhile (a(b)) /`/.exec(c)\n~type B = 1\nfor await (const a of b) /`/.exec(a)\n~type C = 1\n" +
			"const a = (1) / 2 + `/`.length\n~type D = 1\na.if(b) / `/`.length\n~type E = 1\nfunction f() {}\n/`/.test(b)\n~type F = 1\n~type G = B\n  /`/.test(b)\n~type H = 1\n" +
			"const b = 4\n  / `/`.length\n~type I = 1\na++ / `/`.length\n~type J = 1\na! / `/`.length\n~type K = 1\nconst c = a + /`/.source\n~type L = 1\n" +
			"const d = a !== /`/ || !/`/.test(a)\n~type M = 1\nrun()\n!/`/.test(a)\n~type N = 1\nconst e = { if: (a) / `/`.length }\n~type O = 1\nexport default /`/\n~type P = 1\nfunction g() {}!/`/.test(a)\n~type Q = 1\nconst f = \"a \\\n `\"\n~type R = 1\nconst g = `\ntype S = 1\n`\nwith (a) /`/.test(b)\n~type T = 1\n",
		"tags.tsx": "const a = <p>\n  <Icon\n    name=\"x\"\n  /> {`${b}/${c}`}\n</p>\n~type A = 1\nconst b = <p>\n  <A\n    c={1}\n  /><b d={`a/${b}`}></b>\n</p>\n~type B = 1\nconst c = b\n  /c + `x/y`.length\n~type C = 1\n",
		"notes.ts": "~export type A = 1 /* a\n~  long note */\nexport const a = 1\n~import { type A } from './a' /* one\n~two */\nrun()\n~type B = 1 /* note\n */ run()\n" +
			"~type C = 'a' /* one\n~  two */ | 'b' /* three\n~  four */\n~  | 'c'\nrun()\n~type D = /* one\n~  two */ 'a'\nrun()\n",
		"brackets.ts": "~declare const enum Flags { A = 1 << 0 }\nexport function f(a: number, b: number) { return a > b || b > 1 }\n~declare enum More {\n~  A = 1 << 0, B = 1 << 1,\n~  C = 8 >> 1\n~}\nrun()\n" +
			"~type P = `${Uppercase<`<`>}`\nexport const over = 4 > 3\n~type Q = `${{ a: `}` }['a']}(`\nrun()\n~type R = Map<{ a: Array<1> }, <T>(a: T) => T>\nrun()\n~type S = Array<<T>(a: T) => T>\nrun()\n~type T = 'a\\\n~  (b'\nrun()\n",
		"words.ts": "~declare const source: typeof from\nrun()\n~export declare const other: typeof from\nrun()\n~export type From = typeof from\nexport const a = 1\n~type A = is\nrun()\n~type R = typeof readonly\nrun()\n~type S = typeof asserts\nrun()\n~type I = infer\nrun()\n" +
			"~import type A from\n~  './a'\nrun()\n~type K<T> = keyof\n~  T\nrun()\n",
		"letters.ts": "~export interface ɵA {\n~  a: 1\n~}\n~type ɵB = ɵis\nrun()\n~type C = éfrom\nrun()\n~import { type ɵA as é } from './a'\n",
		"one.ts":     "interface A { a: 1 } const b = 1\ntype B = 1; run()\n",
		"open.ts":    "type A = {\n  a: 1\n",
		"plain.js":   "interface = 1\ntype A = 1\n",
		"no.rb":      "\"\"\"a\"\"\"\n",
		"crlf.py":    "def f():\r\n~    \"\"\"Doc.\r\n~    \"\"\"\r\n    return 1\r\n",
		"crlf.ts":    "~type A =\r\n~  | 'a'\r\nconst b = 1\r\n",
		"unended.py": "def f():\n    \"\"\"Doc.\n",
	} {
		lines := strings.SplitAfter(text, "\n")
		body := strings.ReplaceAll(strings.Join(lines, ""), "\n"+mark, "\n")
		body = strings.TrimPrefix(body, mark)
		unread := unreadLines(name, []byte(body))
		for index := range unread {
			if want := strings.HasPrefix(lines[index], mark); unread[index] != want {
				t.Errorf("%s:%d unread %t, want %t: %s", name, index+1, unread[index], want, lines[index])
			}
		}
	}
}

// What only people or a type checker read asks for no test, and says nothing about
// the code beside it.
func TestUnreadChangesAskForNothing(t *testing.T) {
	bun := "bun test"
	if _, err := exec.LookPath("bun"); err != nil {
		t.Skip("bun is not installed")
	}
	const fee = "def fee():\n    \"\"\"Give the fee.\n\n    It is one.\n    \"\"\"\n    return 1\n"
	const script = "export function fee(): number {\n  return 1\n}\n"
	pythonTest := func(want string) string {
		return "import fees\n\ndef test_fee():\n    assert fees.fee() == " + want + "\n"
	}
	scriptTest := func(want string) string {
		return "import { expect, test } from 'bun:test'\nimport { fee } from './fee'\n\ntest('fee', () => { expect(fee()).toBe(" + want + ") })\n"
	}
	two := strings.NewReplacer("return 1", "return 2")
	documented := strings.NewReplacer("It is one.", "It is two.\n    # and no comment\n\n    More.")
	const types = "export interface Price {\n  cents: number\n}\n\nexport type Unit = 'a' | 'b'\n\n"
	for _, tc := range []struct {
		name       string
		python     bool
		base, edit files
		want       challenge.Result
	}{
		{"a docstring alone", true, files{"fees.py": fee, "test_fees.py": pythonTest("1")}, files{"fees.py": documented.Replace(fee)}, challenge.NoCodeChange},
		{"a docstring beside code", true, files{"fees.py": fee}, files{"fees.py": two.Replace(documented.Replace(fee)), "test_fees.py": pythonTest("2")}, challenge.Supported},
		{"an untested line below a docstring", true, files{"fees.py": fee}, files{"fees.py": two.Replace(documented.Replace(fee)) + "\n\ndef cap():\n    \"\"\"Doc.\"\"\"\n    return 3\n", "test_fees.py": pythonTest("2")}, challenge.PartlyUnnoticed},
		{"a docstring that a test reads", true, files{"fees.py": fee}, files{"fees.py": documented.Replace(fee), "test_fees.py": "import fees\n\ndef test_help():\n    assert \"It is two\" in fees.fee.__doc__\n"}, challenge.Supported},
		{"types alone", false, files{"fee.ts": script, "fee.test.ts": scriptTest("1")}, files{"fee.ts": types + script}, challenge.NoCodeChange},
		{"types beside code", false, files{"fee.ts": script}, files{"fee.ts": types + two.Replace(script), "fee.test.ts": scriptTest("2")}, challenge.Supported},
		{"types in a file of their own", false, files{"fee.ts": script}, files{"types.ts": types, "fee.ts": "import type { Price } from './types'\n\nexport function fee(): number {\n  const one: Price = { cents: 2 }\n  return one.cents\n}\n", "fee.test.ts": scriptTest("2")}, challenge.Supported},
		{"an untested value below a type without a semicolon", false, files{"fee.ts": script}, files{"fee.ts": two.Replace(script) + "\nexport type Make = typeof Array.from\n\nexport const cap = 3\n", "fee.test.ts": scriptTest("2")}, challenge.PartlyUnnoticed},
		{"a type in an import", false, files{"fee.ts": "import { one } from './one'\n\n" + script + "\nexport { one }\n", "one.ts": "export const one = 1\nexport type One = 1\n"}, files{"fee.ts": "import { one, type One } from './one'\n\n" + two.Replace(script) + "\nexport { one }\n\nexport type Two = One\n", "fee.test.ts": scriptTest("2")}, challenge.Supported},
		{"an untested value below a type that ends with a template", false, files{"fee.ts": script + "\nexport type Text = `fee\n  ${string}\n`\n"}, files{"fee.ts": two.Replace(script) + "\nexport type Text = `fee\n  ${string}\n`\nexport const cap = 3\n", "fee.test.ts": scriptTest("2")}, challenge.PartlyUnnoticed},
		{"an untested value below a type with a long note", false, files{"fee.ts": script + "\nexport type Text = 1 /* a\n  long note */\n"}, files{"fee.ts": two.Replace(script) + "\nexport type Text = 1 /* a\n  long note */\nexport const cap = 3\n", "fee.test.ts": scriptTest("2")}, challenge.PartlyUnnoticed},
		{"an untested value below types", false, files{"fee.ts": script}, files{"fee.ts": types + two.Replace(script) + "\nexport const cap = 3\n", "fee.test.ts": scriptTest("2")}, challenge.PartlyUnnoticed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			command := bun
			if tc.python {
				command = pytestCommand(t)
			}
			p := newProject(t, command, tc.base)
			p.write(tc.edit)
			p.prove()
			p.expect(p.challenge(Options{}), tc.want, "")
		})
	}
}
