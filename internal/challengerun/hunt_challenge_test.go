//go:build !windows

package challengerun

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/challenge"
)

const usedTest = "package v\n\nimport \"testing\"\n\nfunc TestUsed(t *testing.T) {\n\tif Used() != 7 {\n\t\tt.Fatal()\n\t}\n}\n"
const usedAndForgotten = "package v\n\nfunc Used() int { return 7 }\n\nfunc Forgotten() int { return 9 }\n"

func huntedChallenge(t *testing.T, command string, base, change files, want challenge.Result, options ...Options) Report {
	t.Helper()
	p := newProject(t, command, base)
	for name, body := range change {
		if body == "" {
			if err := os.Remove(filepath.Join(p.root, name)); err != nil {
				t.Fatal(err)
			}
			delete(change, name)
		}
	}
	p.write(change)
	p.prove()
	var report Report
	for _, one := range append([]Options{{}, {Detail: true}}, options...) {
		report = p.challenge(one)
		if report.Result != want {
			t.Errorf("%+v: %s %s, want %s: %+v", one, report.Result, report.Reason, want, report.Detail)
		}
	}
	return report
}

func TestHuntedChallenges(t *testing.T) {
	old := files{"go.mod": goModule, "old.go": "package v\n\nfunc Old() int { return 1 }\n", "old_test.go": goTest("Old", "\tOld()")}
	with := func(more files) files {
		all := files{}
		for name, body := range old {
			all[name] = body
		}
		for name, body := range more {
			all[name] = body
		}
		return all
	}
	t.Run("one line functions", func(t *testing.T) {
		t.Parallel()
		huntedChallenge(t, "go test ./...", old, files{"new.go": usedAndForgotten, "new_test.go": usedTest}, challenge.PartlyUnnoticed)
	})
	t.Run("behind the limit", func(t *testing.T) {
		t.Parallel()
		base, change, tests := files{}, files{}, ""
		for n := range 8 {
			base[fmt.Sprintf("f%d.go", n)] = fmt.Sprintf("package v\n\nfunc F%d() int { return 1 }\n", n)
			change[fmt.Sprintf("f%d.go", n)] = fmt.Sprintf("package v\n\nfunc F%d() int { return 2 }\n", n)
			tests += fmt.Sprintf("\tif F%d() != 2 {\n\t\tt.Fatal()\n\t}\n", n)
		}
		change["f_test.go"] = goTest("F", tests+"\tif Used() != 7 {\n\t\tt.Fatal()\n\t}")
		change["new.go"] = usedAndForgotten
		huntedChallenge(t, "go test ./...", with(base), change, challenge.Supported)
	})
	t.Run("many statements", func(t *testing.T) {
		t.Parallel()
		long := "package v\n\nfunc Used() int {\n\tn := 0\n" + strings.Repeat("\tn++\n\tn--\n", 420) + "\treturn n + 7\n}\n\nfunc Forgotten() int { return 9 }\n"
		p := newProject(t, "go test ./...", old)
		p.write(files{"new.go": long, "new_test.go": usedTest})
		p.prove()
		p.expect(p.challenge(Options{}), challenge.PartlyUnnoticed, "")
		p.expect(p.challenge(Options{Detail: true, Budget: 20 * time.Second}), challenge.PartlyUnnoticed, "")
	})
	t.Run("a program behind the test cache", func(t *testing.T) {
		t.Parallel()
		run := func(want string) string {
			return goTest("Run", "\tout, _ := exec.Command(\"go\", \"run\", \"./cmd/x\").CombinedOutput()\n\tif strings.TrimSpace(string(out)) != \""+want+"\" {\n\t\tt.Fatal(string(out))\n\t}")
		}
		imports := func(text string) string {
			return strings.Replace(text, "import \"testing\"", "import (\n\t\"os/exec\"\n\t\"strings\"\n\t\"testing\"\n)", 1)
		}
		program := func(text string) string {
			return "package main\n\nfunc main() { println(\"" + text + "\") }\n"
		}
		huntedChallenge(t, "go test ./...", files{"go.mod": goModule, "a.go": "package v\n", "cmd/x/main.go": program("one"), "run_test.go": imports(run("one"))},
			files{"cmd/x/main.go": program("two"), "run_test.go": imports(run("two"))}, challenge.ExpectationsChanged)
	})
	t.Run("hidden build tags", func(t *testing.T) {
		t.Parallel()
		huntedChallenge(t, "make test", with(files{"Makefile": "test:\n\tgo test -tags foo ./...\n"}),
			files{"new.go": "package v\n\nfunc Used() int { return 7 }\n", "new_test.go": "//go:build foo\n\npackage v\n\nimport \"testing\"\n\nfunc TestUsed(t *testing.T) { Used() }\n"}, challenge.Unnoticed)
	})
	t.Run("changed signature", func(t *testing.T) {
		t.Parallel()
		huntedChallenge(t, "go test ./...", with(files{"add.go": "package v\n\nfunc Add(a, b int) int { return a + b }\n", "add_test.go": goTest("Add", "\tif Add(1, 2) != 3 {\n\t\tt.Fatal()\n\t}")}),
			files{"add.go": "package v\n\nfunc Add(a, b, c int) int {\n\tif c > 5 {\n\t\treturn 0\n\t}\n\treturn a + b\n}\n", "add_test.go": goTest("Add", "\tif Add(1, 2, 0) != 3 {\n\t\tt.Fatal()\n\t}")}, challenge.Unnoticed)
	})
	t.Run("own binary with an empty environment", func(t *testing.T) {
		t.Parallel()
		report := huntedChallenge(t, "go test ./...", old, files{"new.go": "package v\n\nfunc Version() string { return \"v2\" }\n\nfunc Used() int { return 7 }\n",
			"new_test.go": "package v\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"os/exec\"\n\t\"strings\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tif os.Getenv(\"CHILD\") != \"\" {\n\t\tfmt.Print(Version())\n\t\tos.Exit(0)\n\t}\n\tos.Exit(m.Run())\n}\n\nfunc TestChild(t *testing.T) {\n\tc := exec.Command(os.Args[0])\n\tc.Env = []string{\"CHILD=1\"}\n\tout, _ := c.Output()\n\tif !strings.Contains(string(out), \"v2\") || Used() != 7 {\n\t\tt.Fatal(string(out))\n\t}\n}\n"}, challenge.Supported)
		for _, part := range report.Detail.Parts {
			if part.Function == "Version" && part.State != challenge.Noticed {
				t.Errorf("%+v", part)
			}
		}
	})
	t.Run("removed file beside a changed manifest", func(t *testing.T) {
		t.Parallel()
		huntedChallenge(t, "go test ./...", with(files{"gzip.go": "package v\n\nvar formats = map[string]bool{}\n", "register.go": "package v\n\nfunc init() { formats[\"gzip\"] = true }\n"}),
			files{"go.mod": goModule + "\n// note\n", "register.go": "", "new.go": "package v\n\nfunc Used() int { return 7 }\n", "new_test.go": usedTest}, challenge.PartlyUnnoticed)
	})
}

func TestShortBudgetSaysSo(t *testing.T) {
	t.Parallel()
	p := newProject(t, "go test ./...", files{"go.mod": goModule, "old.go": "package v\n\nfunc Old() int { return 1 }\n"})
	p.write(files{"new.go": usedAndForgotten, "new_test.go": strings.Replace(usedTest, "\tif Used", "\ttime.Sleep(2 * time.Second)\n\tif Used", 1)})
	p.sh(`sed -i.bak 's/import "testing"/import ("testing"; "time")/' new_test.go && rm new_test.go.bak`)
	p.prove()
	report := p.challenge(Options{Budget: 11 * time.Second})
	if report.Result == challenge.Supported {
		t.Fatalf("an unfinished check looks finished: %+v", report.Detail)
	}
}

func TestStringContentIsNoComment(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []bool
	}{
		{"a.py", "x = \"\"\"\n# title\n\"\"\"\n# comment\ny = '#'\n", []bool{false, true, true, false, false}},
		{"a.py", "x = 'a\\'b' # '''\n# c\n", []bool{false, false}},
		{"a.go", "package a\nvar r = '`'\nvar s = `\n// text\n`\n// comment\n", []bool{false, false, false, true, true, false}},
		{"a.sh", "cat <<EOF\n# text\nEOF\n# comment\n", []bool{false, true, true, false}},
		{"a.ts", "const a = '`';\nconst b = `\n// text\n`;\n", []bool{false, false, true, true}},
	} {
		if got := linesInStrings(tc.name, []byte(tc.body)); fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	p := newProject(t, "sh test.sh", files{"a.sh": "cat <<EOF\n# one\nEOF\n", "test.sh": "sh a.sh > /dev/null\n"})
	p.write(files{"a.sh": "cat <<EOF\n# two\nEOF\n"})
	p.prove()
	p.expect(p.challenge(Options{}), challenge.Unnoticed, "")
}

func TestSwitchesWithSpaceInPath(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "with space")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECONC_CLAUDE_STATE_DIR", directory)
	huntedChallenge(t, "go test ./...", files{"go.mod": goModule, "old.go": "package v\n\nfunc Old() int { return 1 }\n"}, files{"new.go": usedAndForgotten, "new_test.go": usedTest}, challenge.PartlyUnnoticed)
}
