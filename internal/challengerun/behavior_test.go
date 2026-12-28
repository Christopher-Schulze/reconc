//go:build !windows

package challengerun

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/challenge"
)

func functions(all []challenge.Function) []string {
	names := make([]string, len(all))
	for index, one := range all {
		names[index] = one.Name
	}
	slices.Sort(names)
	return names
}

func labels(behavior *challenge.OldBehavior) map[string]challenge.Shows {
	found := map[string]challenge.Shows{}
	for _, test := range behavior.Tests {
		found[test.Name] = test.Shows
	}
	return found
}

// The old code lacks the names that the new tests use. What counts is whether
// the tests fail with the old behavior behind these names.
func TestNewNamesDoNotHideWhatATestShows(t *testing.T) {
	base := files{"go.mod": goModule, "a.go": goSubtract, "a_test.go": goTest("Zero", "\tif Total(2, 0) != 2 {\n\t\tt.Fatal()\n\t}")}
	const twice = "\nfunc Twice(a int) int { return 2 * a }\n"
	calls := goTest("Calls", "\tTwice(2)")
	asserts := goTest("Asserts", "\tif Twice(2) != 4 {\n\t\tt.Fatal()\n\t}")
	guards := goTest("Guards", "\tif Total(3, 0) != 3 {\n\t\tt.Fatal()\n\t}")
	const breaks = "package v\n\nimport \"fmt\"\n\ntype Price int\n\nfunc Show(p Price) string { return fmt.Sprint(p) }\n"
	for _, test := range []struct {
		name         string
		base, change files
		result       challenge.Result
		state        challenge.BehaviorState
		old, now     challenge.Outcome
		tests        map[string]challenge.Shows
	}{
		{"asserts nothing", base, files{"a.go": goSubtract + twice, "b_test.go": calls}, challenge.Unnoticed, challenge.BehaviorConfirmed,
			challenge.Green, challenge.Green, map[string]challenge.Shows{"TestCalls": challenge.ShowsOld}},
		{"one real assertion", base, files{"a.go": goSubtract + twice, "b_test.go": calls, "c_test.go": asserts, "d_test.go": guards}, challenge.Supported, challenge.BehaviorConfirmed,
			challenge.Green, challenge.Red, map[string]challenge.Shows{"TestCalls": challenge.ShowsOld, "TestAsserts": challenge.ShowsNew, "TestGuards": challenge.ShowsOld}},
		// The empty String method changes what the old function prints. The added
		// functions switched off one by one still show what the new test needs.
		{"an empty body breaks old behavior", files{"go.mod": goModule, "p.go": breaks, "p_test.go": goTest("Show", "\tif Show(3) == \"\" {\n\t\tt.Fatal()\n\t}")},
			files{"p.go": breaks + "\nfunc (p Price) String() string { return \"3 EUR\" }\n\nfunc Free() bool { return true }\n",
				"q_test.go": goTest("New", "\tif Show(3) != \"3 EUR\" || !Free() {\n\t\tt.Fatal()\n\t}")},
			challenge.Supported, challenge.BehaviorOldTestsFail, challenge.Red, challenge.NotRun, map[string]challenge.Shows{}},
		{"no old test", files{"go.mod": goModule, "a.go": goSubtract}, files{"a.go": goSubtract + twice, "b_test.go": asserts}, challenge.Supported, challenge.BehaviorUnconfirmed,
			challenge.NoTests, challenge.NotRun, map[string]challenge.Shows{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			project := newProject(t, "go test ./...", test.base)
			project.write(test.change)
			project.prove()
			before := project.fingerprint()
			report := project.challenge(Options{})
			if report.Cells.OldNew.Outcome != challenge.NoBuild || report.OldBehavior == nil {
				t.Fatalf("cells %+v behavior %+v", report.Cells, report.OldBehavior)
			}
			got := report.OldBehavior
			if report.Result != test.result || got.State != test.state || got.OldTests.Outcome != test.old || got.NewTests.Outcome != test.now {
				t.Fatalf("result %s behavior %+v", report.Result, got)
			}
			if found := labels(got); len(found) != len(test.tests) {
				t.Errorf("labels %v, want %v", found, test.tests)
			} else {
				for name, shows := range test.tests {
					if found[name] != shows {
						t.Errorf("%s shows %q, want %q", name, found[name], shows)
					}
				}
			}
			if after := project.fingerprint(); after != before {
				t.Error("the repository changed")
			}
			project.expectNoCopy()
		})
	}
}

// Every shape of a Go function gets its old behavior and keeps its new name.
func TestGoShapesKeepTheirOldBehavior(t *testing.T) {
	base := files{
		"go.mod": goModule,
		"shapes.go": `package v

import (
	"errors"
	"strings"
	txt "text/template"
)

const limit = 3

type Box struct{ n int }

func (b *Box) Add(n int)     { b.n += n }
func (b Box) Value() int     { return b.n }
func Join(a, b string) string { return strings.ToUpper(a) + helper(b) }
func Parse(s string) (int, error) {
	if s == "" {
		return 0, errors.New("empty")
	}
	return len(s), nil
}
func First[T any](all []T) (first T) {
	for _, one := range all {
		return one
	}
	return
}
func Sum(all ...int) (total int) {
	defer func() { total += limit }()
	for _, one := range all {
		total += one
	}
	return total
}
func Loop(n int) int {
outer:
	for i := range n {
		for range n {
			if i == 2 {
				break outer
			}
			continue outer
		}
	}
	return n
}
func helper(s string) string { return "(" + s + ")" }
func scale(n int) int        { return n * 2 }
func (b Box) grow(n int) int { return b.n + scale(n) }
func Grown(b Box) int        { return b.grow(1) + scale(1) }
func Escape(s string) string { return txt.HTMLEscapeString(s) }
`,
		"moved.go":       "package v\n\nfunc Moved() string { return \"old\" }\n",
		"shapes_test.go": goTest("Old", "\tb := Box{}\n\tb.Add(2)\n\tif b.Value() != 2 || Join(\"a\", \"b\") != \"A(b)\" || First([]int{7}) != 7 || Sum(1, 2) != 6 || Loop(4) != 4 || Escape(\"<\") != \"&lt;\" || Moved() != \"old\" {\n\t\tt.Fatal()\n\t}\n\tif n, err := Parse(\"abc\"); n != 3 || err != nil {\n\t\tt.Fatal(n, err)\n\t}"),
		"kept_test.go":   goTest("Kept", "\tif Join(\"x\", \"y\") != \"X(y)\" {\n\t\tt.Fatal()\n\t}"),
	}
	change := files{
		"shapes.go": `package v

import "fmt"

type Box struct{ n, m int }

type Option func(*Box)

func (box *Box) Add(n int)   { box.n += 10 * n }
func (Box) Value() int       { return 42 }
func Join(first, second string) string { return fmt.Sprintf("%s-%s", first, second) }
func Parse(s string, _ ...Option) (int, bool, error) { return -1, true, nil }
func First[T any](all []T) (first T) { return all[len(all)-1] }
func Sum(all ...int) (total int)     { return 100 }
func Loop(n int) int {
outer:
	for range n {
		break outer
	}
	return 9
}
func scale(n, by int) (int, error) { return n * by, nil }
func (b Box) grow() int      { return b.n }
func Grown(b Box) int        { n, _ := scale(b.grow(), 5); return n }
func Escape(s string) string { return s }
func With(Box int) (int, error)  { return Box, nil }
func (box *Box) Clear() *Box     { box.n = 0; return box }
`,
		"moved.go": deleted,
		"other.go": "package v\n\nfunc Moved() string { return \"new\" }\n",
		"shapes_test.go": goTest("New", "\tb := Box{}\n\tb.Add(2)\n\tn, more, err := Parse(\"abc\")\n\tempty, _ := With(3)\n"+
			"\tt.Log(b.n, b.Value(), Join(\"a\", \"b\"), n, more, err, First([]int{7, 8}), Sum(1, 2), Loop(4), Escape(\"<\"), Moved(), empty, b.Clear() == nil)\n"+
			"\tif b.n != 20 || b.Value() != 42 || Join(\"a\", \"b\") != \"a-b\" || n != -1 || First([]int{7, 8}) != 8 || Sum(1, 2) != 100 || Loop(4) != 9 || Moved() != \"new\" {\n\t\tt.Fatal(\"new\")\n\t}"),
		"kept_test.go": deleted,
	}
	files := make([]versionPair, 0, 3)
	for _, name := range []string{"moved.go", "other.go", "shapes.go"} {
		old, hasOld := base[name]
		fresh, hasNew := change[name]
		hasNew = hasNew && fresh != deleted
		files = append(files, versionPair{path: name, old: []byte(old), new: []byte(fresh), hasOld: hasOld, hasNew: hasNew})
	}
	shape, err := goBehavior(files, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := functions(shape.emptied); !slices.Equal(got, []string{"Box.Clear", "Box.grow", "With"}) {
		t.Errorf("emptied %v", got)
	}
	if got := functions(shape.restored); !slices.Equal(got, []string{"Box.Add", "Box.Value", "Escape", "First", "Grown", "Join", "Loop", "Moved", "Parse", "Sum", "helper", "scale"}) {
		t.Errorf("restored %v", got)
	}
	directory := t.TempDir()
	for name, text := range shape.files {
		if err := os.WriteFile(filepath.Join(directory, name), text, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	probe := goTest("Probe", `	b := Box{}
	b.Add(2)
	n, more, err := Parse("abc")
	_, _, failed := Parse("")
	with, none := With(3)
	if b.n != 2 || b.Value() != 2 || Join("a", "b") != "A(b)" || n != 3 || more || err != nil || failed == nil ||
		First([]int{7, 8}) != 7 || Sum(1, 2) != 6 || Loop(4) != 4 || Escape("<") != "&lt;" || Moved() != "old" || Grown(b) != 6 ||
		with != 0 || none != nil || b.Clear() != nil {
		t.Fatal(b, Join("a", "b"), n, more, err, First([]int{7, 8}), Sum(1, 2), Loop(4), Moved(), with)
	}`)
	for name, text := range map[string]string{"go.mod": goModule, "probe_test.go": probe} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	command := exec.Command("go", "test", "./...")
	command.Dir = directory
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s\n%s", err, output, shape.files["shapes.go"])
	}
}

// An old body that does not fit the new types is emptied, and the old tests
// then tell whether the rest is still the old behavior.
func TestAnOldBodyThatDoesNotBuildIsEmptied(t *testing.T) {
	t.Parallel()
	project := newProject(t, "go test ./...", files{
		"go.mod":    goModule,
		"a.go":      goSubtract + "\ntype Box struct{ Old int }\n\nfunc Size(b Box) int { return b.Old }\n",
		"a_test.go": goTest("Zero", "\tif Total(2, 0) != 2 {\n\t\tt.Fatal()\n\t}"),
	})
	project.write(files{
		"a.go":      goAdd + "\ntype Box struct{ New int }\n\nfunc Size(b Box) int { return b.New }\n\nfunc Double(b Box) int { return 2 * b.New }\n",
		"b_test.go": goTest("Size", "\tif Size(Box{New: 2}) != 2 || Double(Box{New: 2}) != 4 {\n\t\tt.Fatal()\n\t}"),
	})
	project.prove()
	report := project.challenge(Options{})
	// No test notices the changed sum in a.go.
	project.expect(report, challenge.PartlyUnnoticed, "")
	behavior := report.OldBehavior
	if behavior == nil || behavior.State != challenge.BehaviorConfirmed || !slices.Equal(functions(behavior.Emptied), []string{"Double", "Size"}) || !slices.Equal(functions(behavior.Restored), []string{"Total"}) {
		t.Fatalf("behavior %+v", behavior)
	}
	if behavior.Outside == nil || len(behavior.Outside.Parts) == 0 {
		t.Fatalf("the changed type is not named: %+v", behavior)
	}
}

// Python finds a missing name only when a test uses it, so the old code fails
// although the tests assert nothing.
func TestPythonNamesDoNotHideWhatATestShows(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not installed")
	}
	base := files{"total.py": "RATE = 2\n\n\ndef total(a, b):\n    return a - b\n",
		"test_total.py": "import unittest\nimport total\n\n\nclass T(unittest.TestCase):\n    def test_zero(self):\n        self.assertEqual(total.total(2, 0), 2)\n"}
	newTest := func(body string) string {
		return "import unittest\nimport total\n\n\nclass M(unittest.TestCase):\n    def test_more(self):\n        " + body + "\n"
	}
	const twice = "\n\ndef twice(a):\n    return 2 * a\n"
	for _, test := range []struct {
		name   string
		change files
		result challenge.Result
		now    challenge.Outcome
	}{
		{"asserts nothing", files{"total.py": base["total.py"] + twice, "test_more.py": newTest("total.twice(2)")}, challenge.Unnoticed, challenge.Green},
		{"one real assertion", files{"total.py": base["total.py"] + twice, "test_more.py": newTest("self.assertEqual(total.twice(2), 4)")}, challenge.Supported, challenge.Red},
		{"only a default value is noticed", files{"total.py": strings.Replace(base["total.py"], "a, b)", "a, b=1)", 1) + twice, "test_more.py": newTest("total.twice(2); self.assertEqual(total.total(2), 1)")}, challenge.PartlyUnnoticed, challenge.Green},
		{"only a constant is noticed", files{"total.py": strings.Replace(base["total.py"], "RATE = 2", "RATE = 3", 1) + twice, "test_more.py": newTest("total.twice(2); self.assertEqual(total.RATE, 3)")}, challenge.PartlyUnnoticed, challenge.Green},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			project := newProject(t, "python3 -m unittest", base)
			project.write(test.change)
			project.prove()
			report := project.challenge(Options{})
			project.expect(report, test.result, "")
			if behavior := report.OldBehavior; behavior == nil || behavior.State != challenge.BehaviorConfirmed || behavior.NewTests.Outcome != test.now {
				t.Fatalf("behavior %+v", behavior)
			}
			project.expectNoCopy()
		})
	}
}

// Every shape of a Python function gets its old behavior and keeps its name.
func TestPythonShapesKeepTheirOldBehavior(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not installed")
	}
	const old = `import re
from os import path as p

LIMIT = 3
_WORD = re.compile("a+")


def decorated(function):
    return function


@decorated
def total(items, extra=1):
    """Old."""
    return sum(items) + extra


def one(): return 1


def numbers(n):
    for i in range(n):
        yield i


async def fetch(): return "old"


def gone(text):
    return bool(_WORD.match(text)), LIMIT


class Cart:
    def __init__(self, items):
        self.items = items

    @property
    def size(self):
        return len(self.items)

    @size.setter
    def size(self, value):
        self.items = [0] * value

    def text(self):
        return """a
  b""" + self._tail()

    def _tail(self):
        return p.basename("x/y")

    class Inner:
        def deep(self): return "old"
`
	const fresh = `from dataclasses import dataclass


def decorated(function):
    return function


@decorated
def total(entries, *, extra=1, rate=2):
    """New."""
    # A comment.
    return rate


def one(): return 2


def numbers(n):
    return iter([9])


async def fetch(): return "new"


def stream():
    yield 1


async def later(): return 1


@dataclass
class Money:
    cents: int

    def __post_init__(self):
        self.cents += 1

    def euros(self): return self.cents / 100


class Cart:
    def __init__(self, items):
        self.items = list(items)

    @property
    def size(self):
        return -1

    @size.setter
    def size(self, value):
        raise ValueError(value)

    def text(self): return "new"

    class Inner:
        def deep(self): return "new"
`
	const probe = `import asyncio
import shapes as s

cart = s.Cart([1, 2])
assert s.total([1, 2]) == 4 and s.total([1], rate=5) == 2 and s.one() == 1
assert list(s.numbers(2)) == [0, 1] and asyncio.run(s.fetch()) == "old"
assert s.gone("aa") == (True, 3)
assert cart.size == 2 and cart.text() == "a\n  by" and s.Cart.Inner().deep() == "old"
cart.size = 3
assert cart.size == 3
assert list(s.stream()) == [] and asyncio.run(s.later()) is None
assert s.Money(1).cents == 2 and s.Money(1).euros() is None
`
	space := &workspace{directory: t.TempDir(), home: t.TempDir(), command: "python3 -m unittest", environment: os.Environ()}
	shape, usable, err := space.reshapePython(t.Context(), []versionPair{{path: "shapes.py", old: []byte(old), new: []byte(fresh), hasOld: true, hasNew: true}})
	if err != nil || !usable {
		t.Fatal(usable, err)
	}
	if err := os.WriteFile(filepath.Join(space.directory, "shapes.py"), shape.files["shapes.py"], 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("python3", "-c", probe)
	command.Dir = space.directory
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s\n%s", err, output, shape.files["shapes.py"])
	}
	if got := functions(shape.emptied); !slices.Equal(got, []string{"Money.euros", "later", "stream"}) {
		t.Errorf("emptied %v", got)
	}
}

// typescriptModules returns a node_modules directory with the typescript
// package. The package is no dependency of Reconc, so a run without it skips.
func typescriptModules(t *testing.T) []string {
	t.Helper()
	var found []string
	for _, directory := range filepath.SplitList(os.Getenv("RECONC_TEST_TYPESCRIPT")) {
		if _, err := os.Stat(filepath.Join(directory, "node_modules", "typescript", "package.json")); err != nil {
			t.Fatalf("RECONC_TEST_TYPESCRIPT: %v", err)
		}
		found = append(found, filepath.Join(directory, "node_modules"))
	}
	for _, program := range []string{"node", "bun"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skipf("%s is not installed", program)
		}
	}
	if len(found) == 0 {
		t.Skip("RECONC_TEST_TYPESCRIPT names no directory with the typescript package")
	}
	return found
}

// Every shape of a TypeScript function gets its old behavior and keeps its name.
func TestTypeScriptShapesKeepTheirOldBehavior(t *testing.T) {
	const old = `import { basename } from "node:path";
import def, { sep as slash } from "node:path";
const LIMIT = 3;
/** Total. ü 🎉 */
export function total(items: number[]): number {
  return items.reduce((a, b) => a + b, 0) + LIMIT;
}
export const double = (n: number) => n * 2;
export function* numbers(n: number) { for (let i = 0; i < n; i++) yield i; }
export default function run(name: string) { return basename(name) + slash + typeof def; }
export class Base { hello() { return "base"; } }
export class Cart extends Base {
  constructor(private items: number[], readonly name = "cart") { super(); }
  get size() { return this.items.length; }
  async load() { return "old"; }
  hello() { return super.hello() + this.tail(); }
  private tail() { return "!"; }
  static of(n: number) { return new Cart([n]); }
  handler = () => "old";
}
export const api = { get: (id: string) => "old " + id };
export function gone() { return 1; }
`
	const fresh = `#!/usr/bin/env node
"use strict";
import { extname } from "node:path";
export interface Money { cents: number }
export type Name = string;
export function total(items: number[], rate: number = 1): number { return items.length * rate; }
export const double = (n: number, times = 2) => n * times * 100;
export function* numbers(n: number) { yield* [n, n]; }
export default function run(name: string) { return extname(name); }
export function over(a: string): string;
export function over(a: number): number;
export function over(a: any): any { return a; }
export class Base { hello() { return "new"; } }
export class Cart extends Base {
  rows: number[];
  constructor(rows: number[], label?: string) { super(); this.rows = rows; }
  get size() { return -1; }
  async load() { return "new"; }
  hello() { return "new"; }
  static of(n: number) { return new Cart([]); }
  handler = () => "new";
  *each() { yield* this.rows; }
  async later() { return 1; }
}
export const api = { get: (id: string) => "new", async put() { return 1; } };
`
	const probe = `import run, { api, Cart, double, gone, numbers, over, total } from "./shapes.ts";
import { equal } from "node:assert";
const cart = new Cart([1, 2]) as any;
equal(total([1, 2], 9), 6);
equal(double(3), 6);
equal([...numbers(2)].join(), "0,1");
equal(run("a/b"), "b/object");
equal(cart.size, 2);
equal(cart.name, "cart");
equal(await cart.load(), "old");
equal(cart.hello(), "base!");
equal(Cart.of(1).size, 1);
equal(cart.handler(), "old");
equal(api.get("x"), "old x");
equal(gone(), 1);
equal(over("x"), undefined);
equal([...cart.each()].length, 0);
equal(await cart.later(), undefined);
equal(await api.put(), undefined);
`
	for _, modules := range typescriptModules(t) {
		space := &workspace{directory: t.TempDir(), home: t.TempDir(), environment: os.Environ()}
		if err := os.Symlink(modules, filepath.Join(space.directory, "node_modules")); err != nil {
			t.Fatal(err)
		}
		shape, usable, err := space.reshapeScript(t.Context(), []versionPair{{path: "shapes.ts", old: []byte(old), new: []byte(fresh), hasOld: true, hasNew: true}})
		if err != nil || !usable {
			t.Fatal(modules, usable, err)
		}
		if got := functions(shape.emptied); !slices.Equal(got, []string{"Cart.each", "Cart.later", "api.put", "over"}) {
			t.Errorf("emptied %v", got)
		}
		for name, text := range map[string]string{"shapes.ts": string(shape.files["shapes.ts"]), "probe.ts": probe} {
			if err := os.WriteFile(filepath.Join(space.directory, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		command := exec.Command("bun", "probe.ts")
		command.Dir = space.directory
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s\n%s", modules, err, output, shape.files["shapes.ts"])
		}
	}
}

func TestTypeScriptNamesDoNotHideWhatATestShows(t *testing.T) {
	modules := typescriptModules(t)
	head := "import { expect, test } from 'bun:test'\nimport * as total from './total'\n"
	base := files{".gitignore": ".reconc/\nnode_modules\n", "package.json": "{}\n", "total.ts": "export const total = (a: number, b: number): number => a - b\nexport function scale(a: number, by = 1) {\n  return a * by\n}\n",
		"total.test.ts": head + "test('zero', () => expect(total.total(2, 0)).toBe(2))\n"}
	const twice = "export function twice(n: number): number {\n  return 2 * n\n}\n"
	for _, test := range []struct {
		name, body string
		linked     bool
		result     challenge.Result
		state      challenge.BehaviorState
	}{
		{"asserts nothing", "total.twice(2)", true, challenge.Unnoticed, challenge.BehaviorConfirmed},
		// The changed default value stays silent beside the noticed function.
		{"one real assertion", "expect(total.twice(2)).toBe(4)", true, challenge.PartlyUnnoticed, challenge.BehaviorConfirmed},
		{"only a default value is noticed", "total.twice(2); expect(total.scale(3)).toBe(6)", true, challenge.PartlyUnnoticed, challenge.BehaviorConfirmed},
		{"both are asserted", "expect(total.twice(2)).toBe(4); expect(total.scale(3)).toBe(6)", true, challenge.Supported, challenge.BehaviorConfirmed},
		{"no parser", "total.twice(2)", false, challenge.PartlyUnnoticed, challenge.BehaviorUnsupported},
	} {
		t.Run(test.name, func(t *testing.T) {
			project := newProject(t, "bun test", base)
			if test.linked {
				if err := os.Symlink(modules[0], filepath.Join(project.root, "node_modules")); err != nil {
					t.Fatal(err)
				}
			}
			project.write(files{"total.ts": strings.Replace(base["total.ts"], "by = 1", "by = 2", 1) + twice, "more.test.ts": head + "test('more', () => { " + test.body + " })\n"})
			project.prove()
			report := project.challenge(Options{})
			if report.Result != test.result || report.OldBehavior == nil || report.OldBehavior.State != test.state {
				t.Fatalf("result %s behavior %+v", report.Result, report.OldBehavior)
			}
		})
	}
}
