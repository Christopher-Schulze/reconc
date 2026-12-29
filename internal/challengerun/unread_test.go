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
