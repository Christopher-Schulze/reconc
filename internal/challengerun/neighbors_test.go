package challengerun

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

// joined marks a change that stays in one part.
const joined = "joined"

// cutAt writes the parts as the first new line of each one, so a case shows
// what became a part of its own.
func cutAt(now [][]byte, parts []hunk) string {
	if len(parts) == 1 {
		return joined
	}
	var starts []string
	for _, one := range parts {
		starts = append(starts, strings.TrimSpace(string(now[lineIndex(one.newStart, one.newSize)])))
	}
	return strings.Join(starts, " | ")
}

func TestNeighborsInEveryLanguage(t *testing.T) {
	replaced := func(text string) string {
		return strings.NewReplacer("1", "2", "old", "new").Replace(text)
	}
	for _, tc := range []struct{ title, name, before, now, want string }{
		{"methods of a class", "x.py", "class A:\n    def a(self): return 1\n    def b(self): return 1\n", "", "class A: | def a(self): return 2 | def b(self): return 2"},
		{"the end of a class", "x.py", "        return 1\nclass B(old):\n    x = 1\n    def b(self): return 1\ny = 1\n", "", "return 2 | class B(new): | def b(self): return 2 | y = 2"},
		{"a nested function", "x.py", "def a():\n    def b(): return 1\n    return 1\ndef c(): return 1\n", "", "def a(): | def c(): return 2"},
		{"a signature with more lines", "x.py", "    return 1\ndef b(\n    x=1,\n) -> int:\n    return 1\ndef c(): return 1\n", "", "return 2 | def b( | def c(): return 2"},
		{"a decorator with more lines", "x.py", "    return 1\n@route(\n    'old',\n)\n@cache\ndef b(): return 1\n", "", "return 2 | @route("},
		{"blank lines", "x.py", "    return 1\n\n\n# old\ndef b():\n    return 1\n", "", "return 2 | # new"},
		{"windows line ends", "x.py", "    return 1\r\n\r\n# old\r\ndef b(): return 1\r\nA = 1\r\n", "", "return 2 | # new | A = 2"},
		{"arguments at the outermost level", "x.py", "T = dict(\na=1,\nb=1,\n)\n", "", joined},
		{"a string with code", "x.py", "T = '''old\ndef a(): return 1\nb = 1\n'''\n", "", joined},
		{"a branch", "x.py", "    A = 1\nelse:\n    A = 1\n", "", joined},
		{"typed values", "x.py", "A: int = 1\nB, C = 1, 1\nD == 1\n", "", "A: int = 2 | B, C = 2, 2"},

		{"a constant beside a function", "x.go", "const a = 1\nfunc B() int { return 1 }\n", "", "const a = 2 | func B() int { return 2 }"},
		{"members of a group", "x.go", "const (\n\ta = 1\n\t// old\n\tb = 1\n\tc, d = 1, 1\n)\n", "", "const ( | a = 2 | // new | c, d = 2, 2"},
		{"fields of a value", "x.go", "var a = T{\n\tb: 1,\n\tc: 1,\n}\n", "", joined},
		{"statements", "x.go", "func A() int {\n\ta := 1\n\tvar b = 1\n\treturn a + b + 1\n}\n", "", joined},
		{"methods", "x.go", "\treturn 1\n}\nfunc (s *S) A(\n\ta int, // old\n) int {\n\treturn 1\n}\n//go:noinline\nfunc (T) A() int { return 1 }\n", "", "return 2 | func (s *S) A( | //go:noinline"},
		{"a block comment", "x.go", "\treturn 1 }\n/* old\nfunc C() {}\n*/\nfunc B() int { return 1 }\n", "", "return 2 } | /* new"},
		{"a raw string", "x.go", "var a = `old\nfunc A() { 1 }\n`\n", "", joined},

		{"methods of a class", "x.ts", "    return 1;\n  }\n  private b(): number {\n    return 1;\n  }\n  c(\n    x: number,\n  ): number {\n    return 1;\n  }\n}\nexport class D extends old {\n", "", "return 2; | private b(): number { | c( | export class D extends new {"},
		{"exports", "x.js", "exports.a = () => 1;\nmodule.exports.b = 1;\nexport let c = 1;\n", "", "exports.a = () => 2; | module.exports.b = 2; | export let c = 2;"},
		{"values inside of a function", "x.js", "function a() {\n  const b = 1;\n  const c = 1;\n  return 1;\n}\n", "", joined},
		{"a literal", "x.js", "const a = {\n  b: 1,\n  c: 1,\n};\nconst d = 1;\n", "", "const a = { | const d = 2;"},
		{"branches", "x.js", "  if (a === 1) {\n    b(1);\n  } else {\n    b(1, 1);\n  }\n", "", joined},

		{"rust", "x.rs", "    1\n}\n/// old\n#[inline]\npub(crate) fn b() -> u8 { 1 }\nconst C: u8 = 1;\nimpl D {\n    fn d() -> u8 { 1 }\n    fn e() -> u8 { 1 }\n}\n", "", "2 | /// new | const C: u8 = 2; | impl D { | fn d() -> u8 { 2 } | fn e() -> u8 { 2 }"},
		{"ruby", "x.rb", "    1\n  end\n  # old\n  def b = 1\n  def c\n    1\n  end\nend\nD = 1\n", "", "2 | # new | def c | D = 2"},
		{"php", "x.php", "        return 1;\n    }\n    #[Old]\n    public function b(): int\n    {\n        return 1;\n    }\n    public static function c() { return 1; }\n", "", "return 2; | #[Old] | public static function c() { return 2; }"},
		{"an unknown language", "x.lua", "a = 1\nb = 1\n", "", joined},

		// A cut has to leave both sides whole.
		{"a function added behind", "x.py", "    return 1\n", "    return 2\ndef b():\n    return 1\n", "return 2 | def b():"},
		{"a method added behind", "x.py", "class A:\n    def a(self): return 1\n", "class A:\n    def a(self): return 2\n    def b(self): return 1\n", "class A: | def a(self): return 2 | def b(self): return 1"},
		{"a method added before a value", "x.py", "    def a(self): return 1\nx = 1\n", "    def a(self): return 2\n    def b(self): return 1\nx = 2\n", "def a(self): return 2 | def b(self): return 1 | x = 2"},
		{"a method added where the class had ended", "x.js", "  a() { return 1; }\n}\n", "  a() { return 2; }\n  b() { return 1; }\n};\n", joined},
		{"a last member without a comma", "x.js", "const o = {\n  a() {\n    return 1;\n  }\n};\n", "const o = {\n  a() {\n    return 2;\n  },\n  b() {\n    return 1;\n  }\n};\n", "const o = { | a() {"},
		{"no line end behind the old text", "x.py", "def a(): return 1", "def a(): return 2\ndef b(): return 1\n", joined},
		{"a class added", "x.py", "def a(): return 1\ndef b(): return 1\n", "def a(): return 2\nclass C:\n    def c(self): return 1\n    def d(self): return 1\ndef b(): return 2\n", "def a(): return 2 | class C: | def b(): return 2"},
		{"a class that was empty", "x.py", "class A: pass\nx = 1\n", "class A:\n    def a(self): return 1\nx = 2\n", "class A: | x = 2"},
		{"other members in a class", "x.py", "class A:\n    def a(self): return 1\nclass B:\n    def b(self): return 1\n", "class A(int):\n    def c(self): return 1\n    def a(self): return 2\nclass B:\n    def b(self): return 2\n", "class A(int): | def a(self): return 2 | class B: | def b(self): return 2"},
		{"functions moved into a class", "x.py", "def a(): return 1\ndef b(): return 1\n", "class C:\n    def a(self): return 1\n    def b(self): return 1\n", joined},
		{"only a comment before", "x.py", "def gone(): return 1\ndef b(): return 1\n", "# gone\n\ndef b(): return 2\n", joined},
		{"a function removed before", "x.py", "    return 1\ndef gone(): return 1\ndef b(): return 1\n", "    return 2\ndef b(): return 2\n", "return 2 | def b(): return 2"},

		// Apart these parts would only show that a name is missing.
		{"a renamed value and its user", "x.py", "OLD = 1\ndef a(): return OLD\ndef b(): return 1\n", "NEW = 1\ndef a(): return NEW\ndef b(): return 2\n", "NEW = 1 | def b(): return 2"},
		{"a renamed function in a comment", "x.go", "func Old() int { return 1 }\nfunc A() int { return 1 }\n", "func New() int { return 1 }\n// A is not New.\nfunc A() int { return 2 }\n", "func New() int { return 1 } | // A is not New."},
	} {
		if tc.now == "" {
			tc.now = replaced(tc.before)
		}
		before, now := splitLines([]byte(tc.before)), splitLines([]byte(tc.now))
		got := separateFunctions(tc.name, []hunk{{1, len(before), 1, len(now)}}, before, now)
		if cuts := cutAt(now, got); cuts != tc.want {
			t.Errorf("%s in %s:\n%s\nwant\n%s", tc.title, tc.name, cuts, tc.want)
		}
		var oldText, newText [][]byte
		for _, one := range got {
			oldText = append(oldText, before[lineIndex(one.oldStart, one.oldSize):][:one.oldSize]...)
			newText = append(newText, now[lineIndex(one.newStart, one.newSize):][:one.newSize]...)
		}
		if !slices.EqualFunc(oldText, before, bytes.Equal) || !slices.EqualFunc(newText, now, bytes.Equal) {
			t.Errorf("%s in %s: other lines in %v", tc.title, tc.name, got)
		}
	}
}

// The rest of the file tells what surrounds the changed lines.
func TestNeighborsInsideOfAFile(t *testing.T) {
	for _, tc := range []struct{ title, name, before, now, want string }{
		{"a statement and a nested function", "x.py", "def a():\n    b = 1\n    def c(): return b\n    return c()\n", "def a():\n    b = 2\n    def c(): return b + 1\n    return c()\n", joined},
		{"nested functions side by side", "x.js", "function a() {\n  const b = () => 1;\n  const c = () => 1;\n  return [b, c];\n}\n", "function a() {\n  const b = () => 2;\n  const c = () => 2;\n  return [b, c];\n}\n", "const b = () => 2; | const c = () => 2;"},
		{"after a nested function", "x.js", "function a() {\n  function b() {\n    return 1;\n  }\n  function c() { return 1; }\n}\n", "function a() {\n  function b() {\n    return 2;\n  }\n  function c() { return 2; }\n}\n", "return 2; | function c() { return 2; }"},
		{"members of an unchanged group", "x.go", "package v\n\nconst (\n\ta = 1\n\tb = 1\n)\n", "package v\n\nconst (\n\ta = 2\n\tb = 2\n)\n", "a = 2 | b = 2"},
	} {
		before, now := splitLines([]byte(tc.before)), splitLines([]byte(tc.now))
		from, end := 0, 0
		for bytes.Equal(before[from], now[from]) {
			from++
		}
		for bytes.Equal(before[len(before)-1-end], now[len(now)-1-end]) {
			end++
		}
		whole := hunk{from + 1, len(before) - from - end, from + 1, len(now) - from - end}
		if cuts := cutAt(now, separateFunctions(tc.name, []hunk{whole}, before, now)); cuts != tc.want {
			t.Errorf("%s in %s:\n%s\nwant\n%s", tc.title, tc.name, cuts, tc.want)
		}
	}
}
