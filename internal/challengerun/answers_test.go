//go:build !windows

package challengerun

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/challenge"
)

// A run that says less must never take the place of an answer.
func TestAnswersThatAreNotRecorded(t *testing.T) {
	slow := goTest("A", "\ttime.Sleep(4 * time.Second)\n\t_ = Total(3, 1)")
	slow = strings.Replace(slow, "import \"testing\"", "import (\n\t\"testing\"\n\t\"time\"\n)", 1)
	stored := func(p *project) []challenge.Receipt {
		all, err := challenge.Load(p.root, time.Now())
		if err != nil {
			p.t.Fatal(err)
		}
		return all
	}
	t.Run("a small budget", func(t *testing.T) {
		t.Parallel()
		p := newProject(t, "go test ./...", files{"go.mod": goModule, "a.go": goSubtract, "a_test.go": slow})
		p.write(files{"a.go": goAdd})
		p.prove()
		p.expect(p.challenge(Options{Budget: 2 * time.Second}), challenge.Inconclusive, challenge.BudgetReached)
		p.expect(p.challenge(Options{Budget: 2 * time.Second, Detail: true}), challenge.Inconclusive, challenge.BudgetReached)
		if all := stored(p); len(all) != 0 {
			t.Fatalf("recorded: %+v", all)
		}
	})
	t.Run("after a finding for another question", func(t *testing.T) {
		t.Parallel()
		p := newProject(t, "sh test.sh", files{"total.sh": "echo 1\n", "test.sh": "sh total.sh\n"})
		p.write(files{"total.sh": "echo 2\n"})
		p.prove()
		p.expect(p.challenge(Options{}), challenge.Unnoticed, "")
		subjects, err := resolve(t.Context(), Options{Repo: p.root})
		if err != nil {
			t.Fatal(err)
		}
		for _, options := range []Options{{}, {Detail: true}, {Build: "true"}} {
			later, _ := subjects[0].question(p.command, options)
			later.Result, later.Reason = challenge.Inconclusive, challenge.ReasonTimeout
			if keep, err := subjects[0].replaces(later, DefaultBudget); err != nil || keep == "" {
				t.Errorf("%+v takes the place of a finding: %v", options, err)
			}
		}
	})
	t.Run("after a change meanwhile", func(t *testing.T) {
		t.Parallel()
		p := newProject(t, "sh test.sh", files{"total.sh": "echo 1\n", "test.sh": "sh total.sh\n"})
		p.write(files{"total.sh": "echo 2\n", "test.sh": "sh total.sh || exit\nsleep 1\n"})
		p.prove()
		for _, tc := range []struct {
			name   string
			result challenge.Result
			reason challenge.Reason
			stored int
		}{{"during.json", challenge.Inconclusive, challenge.RepositoryChanged, 0}, {"during.txt", challenge.Unnoticed, "", 1}} {
			changed := make(chan error, 1)
			go func() {
				time.Sleep(1500 * time.Millisecond)
				changed <- os.WriteFile(filepath.Join(p.root, tc.name), []byte("{}\n"), 0o600)
			}()
			report := p.challenge(Options{})
			if err := errors.Join(<-changed, os.Remove(filepath.Join(p.root, tc.name))); err != nil {
				t.Fatal(err)
			}
			p.expect(report, tc.result, tc.reason)
			if all := stored(p); len(all) != tc.stored {
				t.Fatalf("recorded: %+v", all)
			}
		}
	})
}

// Tests can start a test runner of their own. How this one is asked must not
// reach it.
func TestNestedTestRunners(t *testing.T) {
	two := "package v\n\nfunc F() int { return 1 }\n\n// between\n\nfunc G() int { return 1 }\n"
	t.Run("go", func(t *testing.T) {
		t.Parallel()
		tool := "package v\n\nimport (\n\t\"os/exec\"\n\t\"strings\"\n\t\"testing\"\n)\n\nfunc TestTool(t *testing.T) {\n\tcmd := exec.Command(\"go\", \"test\", \".\")\n\tcmd.Dir = \"testdata/two\"\n\tout, _ := cmd.CombinedOutput()\n\tif strings.Count(string(out), \"--- FAIL\") != 2 {\n\t\tt.Fatal(string(out))\n\t}\n}\n"
		huntedChallenge(t, "go test ./...", files{"go.mod": goModule, "a.go": two, "tool_test.go": tool, "testdata/two/go.mod": "module two\n\ngo 1.27\n",
			"testdata/two/x_test.go": "package two\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { t.Fatal() }\nfunc TestB(t *testing.T) { t.Fatal() }\n"},
			files{"a.go": strings.ReplaceAll(two, "return 1", "return 2"), "f_test.go": goTest("F", "\tif F() != 2 {\n\t\tt.Fatal()\n\t}")}, challenge.PartlyUnnoticed)
	})
	t.Run("pytest", func(t *testing.T) {
		t.Parallel()
		body := "def f(): return 1\n\n\n# between\n\n\ndef g(): return 1\n"
		huntedChallenge(t, pytestCommand(t), files{"m.py": body, "two/check_x.py": "def test_a(): assert 0\ndef test_b(): assert 0\n",
			"test_tool.py": "import subprocess, sys\n\n\ndef test_tool():\n    r = subprocess.run([sys.executable, '-m', 'pytest', 'two/check_x.py'], capture_output=True, text=True)\n    assert '2 failed' in r.stdout\n"},
			files{"m.py": strings.ReplaceAll(body, "return 1", "return 2"), "test_f.py": "import m\n\n\ndef test_f():\n    assert m.f() == 2\n"}, challenge.PartlyUnnoticed)
	})
}

// A build check that does not look at the tests is no proof that they build.
func TestBuildCheckWithoutTheTests(t *testing.T) {
	t.Run("go", func(t *testing.T) {
		t.Parallel()
		tagged := "//go:build integration\n\n"
		huntedChallenge(t, "make test", files{".gitignore": ".reconc/\n*.log\n", "go.mod": goModule, "a.go": "package v\n", "a_test.go": tagged + goTest("A", ""),
			"Makefile": "test:\n\t@go test -tags=integration ./... > test.log 2>&1 || { echo failed; exit 1; }\n"},
			files{"a.go": "package v\n\nfunc New(n int) int { return n * 3 }\n", "b_test.go": tagged + goTest("N", "\t_ = New(2)")}, challenge.Unnoticed)
	})
	t.Run("typescript", func(t *testing.T) {
		t.Parallel()
		total := "export const total = (a: number): number => a\n"
		p := newProject(t, "bun test", files{".gitignore": ".reconc/\nnode_modules\n", "package.json": "{\"type\":\"module\"}\n",
			"tsconfig.json": "{\"compilerOptions\":{\"strict\":true,\"target\":\"ES2022\",\"module\":\"ESNext\",\"moduleResolution\":\"bundler\",\"types\":[]},\"include\":[\"src\"]}\n",
			"src/calc.ts":   total, "tests/calc.test.ts": "import { expect, test } from 'bun:test'\nimport { total } from '../src/calc'\ntest('total', () => expect(total(2)).toBe(2))\n"})
		installTypeScript(p)
		p.write(files{"src/calc.ts": total + "\nexport const tax = (a: number): number => a * 0.19\n",
			"tests/tax.test.ts": "import { test } from 'bun:test'\nimport * as calc from '../src/calc'\ntest('tax', () => { calc.tax(2) })\n"})
		p.prove()
		p.expect(p.challenge(Options{}), challenge.Unnoticed, "")
	})
}

func TestAddedFunctionsThatNoTestEnters(t *testing.T) {
	t.Parallel()
	limit := "package v\n\nfunc Limit(n int) bool {\n\treturn n < 10\n}\n"
	huntedChallenge(t, "go test ./...", files{"go.mod": goModule, "a.go": limit, "a_test.go": goTest("A", "\t_ = Limit(3)")},
		files{"a.go": strings.Replace(limit, "10", "20", 1), "n_test.go": goTest("N", "\tif !Limit(15) {\n\t\tt.Fatal()\n\t}"),
			"b.go": "package v\n\ntype Store struct{ n int }\n\nfunc Purge() int { return (&Store{n: 7}).Delete() }\n",
			"c.go": "package v\n\nfunc (s *Store) Delete() int { return s.n + 41 }\n"}, challenge.PartlyUnnoticed)
}

// A failing run leaves a file behind that makes every later one fail.
func TestSwitchesAreControlled(t *testing.T) {
	t.Parallel()
	test := "package v\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestRun(t *testing.T) {\n\tn := Run()\n\tif n == 0 {\n\t\tt.Fatal(\"does nothing\")\n\t}\n\tf, err := os.OpenFile(\"job.lock\", os.O_CREATE|os.O_EXCL, 0o600)\n\tif err != nil {\n\t\tt.Fatal(\"locked\")\n\t}\n\tf.Close()\n\tif n != 8 {\n\t\tt.Fatal(\"wrong\")\n\t}\n\tos.Remove(\"job.lock\")\n}\n"
	p := newProject(t, "go test -p 1 ./...", files{"go.mod": goModule, "a.go": "package v\n\nfunc Run() int { return 0 }\n", "a_test.go": goTest("Run", "\t_ = Run()")})
	p.write(files{"a.go": "package v\n\nfunc Run(_ ...job) int { job{}.idle(); return 1 + job{}.compute() }\n", "a_test.go": test,
		"b.go": "package v\n\ntype job struct{}\n\nfunc (job) compute() int { return 7 }\n\nfunc (job) idle() int { return 40 + 1 }\n\nvar _ = Run(job{})\n"})
	p.prove()
	for _, detail := range []bool{false, true} {
		report := p.challenge(Options{Detail: detail, Refresh: true})
		p.expect(report, challenge.Inconclusive, challenge.ReasonUnstable)
		for _, part := range report.Detail.Parts {
			if part.Kind == challenge.PartFunction && strings.HasSuffix(part.Function, "idle") && part.State != challenge.PartUnstable {
				t.Fatalf("%+v", report.Detail)
			}
		}
	}
}

func TestRenameAroundAnotherChange(t *testing.T) {
	t.Parallel()
	report := huntedChallenge(t, pytestCommand(t), files{"m.py": "def helper_a(): return 1\nLIMIT = 5\ndef use(): return helper_a()\n", "test_m.py": "import m\n\n\ndef test_a():\n    assert m.LIMIT\n"},
		files{"m.py": "def helper_b(): return 2\nLIMIT = 50\ndef use(): return helper_b()\n", "test_n.py": "import m\n\n\ndef test_b():\n    assert m.use() == 2\n"}, challenge.PartlyUnnoticed)
	want := map[string]challenge.PartState{"m.py:1, 3": challenge.Noticed, "m.py:2": challenge.PartUnnoticed}
	for _, part := range report.Detail.Parts {
		if want[part.Location()] != part.State {
			t.Errorf("%s is %s", part.Location(), part.State)
		}
	}
	if len(report.Detail.Parts) != len(want) || report.Detail.CodeLines != 3 {
		t.Errorf("%+v", report.Detail)
	}
}

// Git matches the end of an added function with that of the changed one.
func TestAdditionsThatEndAlike(t *testing.T) {
	for _, tc := range []struct{ title, name, before, now, want string }{
		{"brackets", "a.js", "size = f(() => {\n  let n = 8;\n  return n;\n});\n", "size = f(() => {\n  let n = 3;\n  return n;\n});\n\nother = f(() => {\n  let n = 6;\n  return n;\n});\n", "let n = 3; |  other = f(() => { let n = 6; return n; });"},
		{"indentation", "a.py", "def size():\n    n = 8\n    return n\n", "def size():\n    n = 3\n    return n\n\n\ndef other():\n    n = 6\n    return n\n", "n = 3 |  def other(): n = 6 return n"},
		{"an added block", "a.js", "x()\n", "if (a) {\n  y()\n\n  z()\n}\n", "if (a) { y() z() }"},
		{"a text with a blank line", "a.js", "limit = 5\n", "limit = 50\nconst text = `\nselect a\n\nfrom b\n`\n", "limit = 50 const text = ` select a from b `"},
		{"a value that goes on", "a.js", "a = [1]\n", "a = [\n\nb]\n", "a = [ b]"},
	} {
		before, now := splitLines([]byte(tc.before)), splitLines([]byte(tc.now))
		from, end := 0, 0
		for from < len(before) && string(before[from]) == string(now[from]) {
			from++
		}
		for end < len(before)-from-1 && string(before[len(before)-1-end]) == string(now[len(now)-1-end]) {
			end++
		}
		found := separateAdditions([]hunk{{from + 1, len(before) - from - end, from + 1, len(now) - from - end}}, before, now, linesInStrings(tc.name, []byte(tc.now)))
		var parts []string
		for _, one := range found {
			at := lineIndex(one.newStart, one.newSize)
			parts = append(parts, strings.Join(strings.Fields(joinLines(now[at:at+one.newSize])), " "))
			// Without the part the rest is what both versions share.
			old := lineIndex(one.oldStart, one.oldSize)
			if one.oldSize == 0 && !strings.HasPrefix(joinLines(now[:at]), joinLines(before[:from])) || old+one.oldSize > len(before) {
				t.Errorf("%s: %+v", tc.title, one)
			}
		}
		if got := strings.Join(parts, " | "); got != strings.Join(strings.Fields(strings.ReplaceAll(tc.want, "|  ", "| ")), " ") {
			t.Errorf("%s: %q, want %q", tc.title, got, tc.want)
		}
	}
}

func joinLines(lines [][]byte) string {
	var text strings.Builder
	for _, line := range lines {
		text.Write(line)
	}
	return text.String()
}

// The shorter command must answer like the whole one.
func TestShorterCommandsAnswerAlike(t *testing.T) {
	inPackage := func(name, text string) string { return strings.Replace(text, "package v", "package "+name, 1) }
	t.Run("packages that share a file", func(t *testing.T) {
		t.Parallel()
		reads := "package store\n\nimport (\n\t\"os\"\n\t\"strconv\"\n\t\"testing\"\n\t\"v/schema\"\n)\n\nfunc TestOpen(t *testing.T) {\n\tbody, _ := os.ReadFile(\"../out/version\")\n\tif string(body) != strconv.Itoa(schema.Version) {\n\t\tt.Fatal(\"built from another schema\")\n\t}\n\tF()\n}\n"
		huntedChallenge(t, "go test -p 1 ./...", files{".gitignore": ".reconc/\nout/\n", "go.mod": goModule, "schema/s.go": "package schema\n\nconst Version = 1\n",
			"schema/s_test.go": "package schema\n\nimport (\n\t\"os\"\n\t\"strconv\"\n\t\"testing\"\n)\n\nfunc TestWrite(t *testing.T) {\n\tos.MkdirAll(\"../out\", 0o755)\n\tos.WriteFile(\"../out/version\", []byte(strconv.Itoa(Version)), 0o600)\n}\n",
			"store/s.go":       "package store\n\nfunc F() int { return 1 }\n", "store/s_test.go": reads},
			files{"schema/s.go": "package schema\n\nconst Version = 2\n", "store/s.go": "package store\n\nfunc F() int { return 2 }\n",
				"store/n_test.go": inPackage("store", goTest("N", "\tif F() != 2 {\n\t\tt.Fatal()\n\t}")), "store/s_test.go": strings.Replace(reads, "\tF()\n", "\tF() // same\n", 1)}, challenge.PartlyUnnoticed)
	})
	two := "package a\n\nfunc F() int { return 1 }\n\nfunc G() int { return 1 }\n"
	t.Run("a first command that cannot fail", func(t *testing.T) {
		t.Parallel()
		huntedChallenge(t, "go test ./a; go test ./b", files{"go.mod": goModule, "a/a.go": two, "a/a_test.go": inPackage("a", goTest("A", "\t_ = F() + G()")),
			"b/b.go": "package b\n\nimport \"v/a\"\n\nfunc H() int { return a.F() }\n", "b/b_test.go": inPackage("b", goTest("H", "\t_ = H()"))},
			files{"a/a.go": strings.ReplaceAll(two, "return 1", "return 2"), "a/n_test.go": inPackage("a", goTest("N", "\tif F() != 2 || G() != 2 {\n\t\tt.Fatal()\n\t}")),
				"b/n_test.go": inPackage("b", goTest("N", "\tif H() != 2 {\n\t\tt.Fatal()\n\t}"))}, challenge.PartlyUnnoticed)
	})
	t.Run("a first command that fails", func(t *testing.T) {
		t.Parallel()
		one := "package a\n\nfunc F() int { return 1 }\n"
		huntedChallenge(t, "go test ./a && go test ./b", files{"go.mod": goModule, "a/a.go": one, "a/a_test.go": inPackage("a", goTest("F", "\tif F() != 1 {\n\t\tt.Fatal()\n\t}")),
			"b/b.go": "package b\n", "b/b_test.go": inPackage("b", goTest("H", ""))},
			files{"a/a.go": strings.Replace(one, "return 1", "return 2", 1), "a/a_test.go": inPackage("a", goTest("F", "\tif F() != 2 {\n\t\tt.Fatal()\n\t}"))}, challenge.ExpectationsChanged)
	})
}

func TestChangesThatLookLikeLayout(t *testing.T) {
	for _, tc := range []struct {
		name, before, now string
		same              bool
	}{
		{"table.tsv", "a b\tc\n", "a\tb\tc\n", false},
		{"list.txt", "a b\n", "a  b\n", false},
		{"a.js", "const a = /x y/;\n", "const a = /x  y/;\n", false},
		{"a.rb", "a = /x y/\n", "a = /x  y/\n", false},
		{"a.js", "a = b  + c;\n", "  a = b + c;\n", true},
		{"a.go", "a  := b / c\n", "a := b / c\n", true},
		{"a.json", "{\n", "  {\n", true},
		{"a.toml", "a = b  c\n", "a = b c\n", false},
	} {
		if got := sameLayoutFree(tc.name, splitLines([]byte(tc.before)), splitLines([]byte(tc.now))); got != tc.same {
			t.Errorf("%s: %q to %q is layout: %t", tc.name, tc.before, tc.now, got)
		}
	}
}

// White space is content inside of a string, whatever the language.
func TestLinesInsideOfStrings(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"a.sh", "a='x\n  y  z\n'\nb=1 # don't\nc=2\n", ".##.."},
		{"a.rs", "let a = \"x\n  y  z\";\nlet b = '\"';\n// \"\nlet c = 1;\n", ".#..."},
		{"a.java", "a = \"\"\"\n  x  y\n  \"\"\";\nb = 'c';\n", ".##."},
		{"a.sql", "select 'x\n  y  z'; -- it's\nselect 1;\n", ".#."},
	} {
		got := ""
		for _, inside := range linesInStrings(tc.name, []byte(tc.body)) {
			got += map[bool]string{false: ".", true: "#"}[inside]
		}
		if got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// One run of added lines can end a test module and go on with code.
func TestCodeBehindATestModule(t *testing.T) {
	got := outsideOf([]lineRange{{from: 3, to: 8}}, []hunk{{oldStart: 5, newStart: 6, newSize: 6}, {oldStart: 1, oldSize: 1, newStart: 1, newSize: 4}, {oldStart: 9, oldSize: 1, newStart: 12, newSize: 1}})
	want := []hunk{{oldStart: 5, newStart: 6, newSize: 3}, {oldStart: 5, newStart: 9, newSize: 3}, {oldStart: 1, oldSize: 1, newStart: 1, newSize: 2}, {oldStart: 1, newStart: 3, newSize: 2}, {oldStart: 9, oldSize: 1, newStart: 12, newSize: 1}}
	if !slices.Equal(got, want) {
		t.Errorf("%+v", got)
	}
}

func TestTestsInAnotherDirectory(t *testing.T) {
	t.Parallel()
	two := "package v\n\nfunc F() int { return 1 }\n\n// between\n\nfunc G() int { return 1 }\n"
	huntedChallenge(t, "go test -C sub ./...", files{"sub/go.mod": goModule, "sub/a.go": two, "sub/a_test.go": goTest("A", "\t_ = F() + G()")},
		files{"sub/a.go": strings.ReplaceAll(two, "return 1", "return 2"), "sub/f_test.go": goTest("F", "\tif F() != 2 {\n\t\tt.Fatal()\n\t}")}, challenge.PartlyUnnoticed)
}

// The compiler of TypeScript reads these tests and does not look for names.
func TestTypeScriptTestsWithoutTypes(t *testing.T) {
	total := "export const total = (a: number): number => a\n"
	for name, test := range map[string]string{
		"no check": "// @ts-nocheck\nimport { test } from 'bun:test'\nimport * as calc from './calc'\ntest('tax', () => { calc.tax(2) })\n",
		"any":      "import { test } from 'bun:test'\nimport * as calc from './calc'\ntest('tax', () => { (calc as any).tax(2) })\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "bun test", files{".gitignore": ".reconc/\nnode_modules\n", "package.json": "{\"type\":\"module\"}\n",
				"tsconfig.json": "{\"compilerOptions\":{\"strict\":true,\"target\":\"ES2022\",\"module\":\"ESNext\",\"moduleResolution\":\"bundler\",\"types\":[]},\"include\":[\"src\"]}\n",
				"src/bun.d.ts":  "declare module 'bun:test' { export const test: any; export const expect: any }\n",
				"src/calc.ts":   total, "src/calc.test.ts": "import { expect, test } from 'bun:test'\nimport { total } from './calc'\ntest('total', () => expect(total(2)).toBe(2))\n"})
			installTypeScript(p)
			p.write(files{"src/calc.ts": total + "\nexport const tax = (a: number): number => a * 0.19\n", "src/tax.test.ts": test})
			p.prove()
			p.expect(p.challenge(Options{}), challenge.Unnoticed, "")
		})
	}
}

func installTypeScript(p *project) {
	p.t.Helper()
	modules := typescriptModules(p.t)[0]
	p.write(files{"node_modules/.bin/tsc": "#!/bin/sh\nexec node '" + filepath.Join(modules, "typescript", "bin", "tsc") + "' \"$@\"\n"})
	if err := errors.Join(os.Chmod(filepath.Join(p.root, "node_modules/.bin/tsc"), 0o700), os.Symlink(filepath.Join(modules, "typescript"), filepath.Join(p.root, "node_modules/typescript"))); err != nil {
		p.t.Fatal(err)
	}
}
