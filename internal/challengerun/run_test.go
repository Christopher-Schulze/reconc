//go:build !windows

package challengerun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/compiler"
	"reconc.dev/reconc/internal/retention"
	"reconc.dev/reconc/internal/runtime/agentsession"
	"reconc.dev/reconc/internal/testtemp"
)

const childRepository = "RECONC_CHALLENGE_TEST_CHILD"

func TestMain(m *testing.M) {
	if repo := os.Getenv(childRepository); repo != "" {
		if _, err := Run(context.Background(), Options{Repo: repo, Refresh: true}); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(testtemp.MainWithSetup(m, setPrivateState))
}

func setPrivateState() (func() error, error) {
	state, err := os.MkdirTemp("", "reconc-challenge-test-")
	if err != nil {
		return nil, err
	}
	// One small test file needs no second worker.
	if err := os.Setenv("VITEST_MAX_WORKERS", "1"); err != nil {
		return nil, errors.Join(err, os.RemoveAll(state))
	}
	// In a Git hook these name the repository of the caller, and the projects of
	// the tests would write into its index.
	for _, name := range repositoryVariables {
		if err := os.Unsetenv(name); err != nil {
			return nil, errors.Join(err, os.RemoveAll(state))
		}
	}
	return func() error { return retention.RemoveTree(state) }, os.Setenv(agentsession.StateRootEnv, state)
}

// project is one real Git repository with a compiled policy.
type project struct {
	t       *testing.T
	root    string
	command string
}

// emptyRepository is the Git directory that every project starts with. Making it
// once saves four processes for each of several hundred projects.
var emptyRepository = sync.OnceValue(func() string {
	root := filepath.Join(os.Getenv(agentsession.StateRootEnv), "empty-repository")
	command := exec.Command("sh", "-c", "git init -q -b main \"$0\" && cd \"$0\" && rm -rf .git/hooks && git config user.name t && git config user.email t@example.com && git config commit.gpgsign false && git config gc.auto 0", root)
	if output, err := command.CombinedOutput(); err != nil {
		panic(fmt.Sprintf("%v: %s", err, output))
	}
	return filepath.Join(root, ".git")
})

// files maps paths to contents. A path without content is deleted.
type files map[string]string

const deleted = "\x00deleted"

func newProject(t *testing.T, command string, base files) *project {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project := &project{t: t, root: root, command: command}
	project.write(files{
		".gitignore":  ".reconc/\n",
		".reconc.yml": "rules:\n  - id: tests\n    kind: require_command_success\n    mode: block\n    message: run the tests\n    when_paths: [\"**/*.{go,mod,py,ts,js,json,sh,rs,snap}\", \"**/testdata/**\"]\n    commands: ['" + command + "']\n",
	})
	project.write(base)
	if err := os.CopyFS(filepath.Join(root, ".git"), os.DirFS(emptyRepository())); err != nil {
		t.Fatal(err)
	}
	if _, err := compiler.CompileRepoPolicy(root, "test"); err != nil {
		t.Fatal(err)
	}
	project.commit("base")
	return project
}

func (p *project) write(contents files) {
	p.t.Helper()
	for path, body := range contents {
		full := filepath.Join(p.root, path)
		if body == deleted {
			if err := os.Remove(full); err != nil {
				p.t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			p.t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			p.t.Fatal(err)
		}
	}
}

func (p *project) sh(script string) string {
	p.t.Helper()
	command := exec.Command("sh", "-c", script)
	command.Dir = p.root
	output, err := command.CombinedOutput()
	if err != nil {
		p.t.Fatalf("%s: %v\n%s", script, err, output)
	}
	return strings.TrimSpace(string(output))
}

func (p *project) commit(message string) {
	p.t.Helper()
	p.sh("git add -A && git commit -q --allow-empty -m '" + message + "'")
}

// prove records that the test command passed, as `reconc exec` does. It does not
// run it: a challenge starts with that run and ends there if it fails.
func (p *project) prove() {
	p.t.Helper()
	binding, err := agentsession.CaptureCommandExecution(p.root)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := agentsession.RecordCommandOutcome(binding, p.command, "success", 0); err != nil {
		p.t.Fatal(err)
	}
}

func (p *project) challenge(options Options) Report {
	p.t.Helper()
	options.Repo = p.root
	report, err := Run(context.Background(), options)
	if err != nil {
		p.t.Fatal(err)
	}
	return report
}

func (p *project) expect(report Report, result challenge.Result, reason challenge.Reason) {
	p.t.Helper()
	if report.Result != result || report.Reason != reason {
		p.t.Fatalf("result %s %s (%s), want %s %s\ncells %+v canary %s interfering %v",
			report.Result, report.Reason, report.Explanation, result, reason, report.Cells, report.Canary, report.Interfering)
	}
}

const (
	goModule   = "module v\n\ngo 1.27\n"
	goSubtract = "package v\n\nfunc Total(a, b int) int {\n\treturn a - b\n}\n"
	goAdd      = "package v\n\nfunc Total(a, b int) int {\n\treturn a + b\n}\n"
)

func goTest(name, body string) string {
	return "package v\n\nimport \"testing\"\n\nfunc Test" + name + "(t *testing.T) {\n" + body + "\n}\n"
}

func TestMatrix(t *testing.T) {
	const goCommand, pythonCommand, shellCommand, bunCommand = "go test ./...", "python3 -m unittest", "sh test.sh", "bun test"
	goBase := files{"go.mod": goModule, "a.go": goSubtract, "a_test.go": goTest("A", "\tif Total(2, 0) != 2 {\n\t\tt.Fatal()\n\t}")}
	pythonBase := files{"total.py": "def total(a, b):\n    return a - b\n",
		"test_total.py": "import unittest\nimport total\n\n\nclass T(unittest.TestCase):\n    def test_zero(self):\n        self.assertEqual(total.total(2, 0), 2)\n"}
	bunBase := files{"package.json": "{}\n", "total.ts": "export const total = (a: number, b: number): number => a - b\n",
		"total.test.ts": "import { expect, test } from 'bun:test'\nimport { total } from './total'\ntest('zero', () => expect(total(2, 0)).toBe(2))\n"}
	shellBase := files{"total.sh": "echo $(($1 - $2))\n", "test.sh": "set -e\ntest \"$(sh total.sh 2 0)\" = 2\n"}
	for _, test := range []struct {
		name    string
		command string
		base    files
		change  files
		result  challenge.Result
		also    challenge.Result
		reason  challenge.Reason
	}{
		{"go feature with a real test", goCommand, goBase,
			files{"a.go": goAdd, "b_test.go": goTest("B", "\tif Total(2, 1) != 3 {\n\t\tt.Fatal()\n\t}")}, challenge.Supported, "", ""},
		{"go feature with an empty test", goCommand, goBase,
			files{"a.go": goAdd, "b_test.go": goTest("B", "\tTotal(2, 1)")}, challenge.Unnoticed, "", ""},
		{"go deleted assertion", goCommand, files{"go.mod": goModule, "a.go": goAdd, "a_test.go": goTest("A", "\tif Total(2, 1) != 3 {\n\t\tt.Fatal()\n\t}")},
			files{"a.go": goSubtract, "a_test.go": goTest("A", "\tTotal(2, 1)")}, challenge.ExpectationsChanged, challenge.Unnoticed, ""},
		{"go skipped test", goCommand, files{"go.mod": goModule, "a.go": goAdd, "a_test.go": goTest("A", "\tif Total(2, 1) != 3 {\n\t\tt.Fatal()\n\t}")},
			files{"a.go": goSubtract, "a_test.go": goTest("A", "\tt.Skip()\n\tif Total(2, 1) != 3 {\n\t\tt.Fatal()\n\t}")}, challenge.ExpectationsChanged, challenge.Unnoticed, ""},
		{"go changed expectation", goCommand, files{"go.mod": goModule, "a.go": goAdd, "a_test.go": goTest("A", "\tif Total(2, 1) != 3 {\n\t\tt.Fatal()\n\t}")},
			files{"a.go": goSubtract, "a_test.go": goTest("A", "\tif Total(2, 1) != 1 {\n\t\tt.Fatal()\n\t}")}, challenge.ExpectationsChanged, "", ""},
		{"go refactoring", goCommand, goBase,
			files{"a.go": "package v\n\nfunc Total(first, second int) int {\n\treturn first - second\n}\n"}, challenge.Unnoticed, "", ""},
		{"go new function breaks the old build", goCommand, goBase,
			files{"a.go": goSubtract + "\nfunc Twice(a int) int { return 2 * a }\n", "b_test.go": goTest("B", "\tif Twice(2) != 4 {\n\t\tt.Fatal()\n\t}")},
			challenge.Supported, "", ""},
		{"go renamed function breaks the old tests", goCommand, goBase,
			files{"a.go": "package v\n\nfunc Sum(a, b int) int {\n\treturn a + b\n}\n", "a_test.go": goTest("A", "\tif Sum(2, 1) != 3 {\n\t\tt.Fatal()\n\t}")},
			challenge.Supported, challenge.OldTestsDoNotBuild, ""},
		{"go red baseline", goCommand, files{"go.mod": goModule, "a.go": goSubtract, "a_test.go": goTest("A", "\tif Total(2, 1) != 9 {\n\t\tt.Fatal()\n\t}")},
			files{"a.go": goAdd, "a_test.go": goTest("A", "\tif Total(2, 1) != 3 {\n\t\tt.Fatal()\n\t}")}, challenge.BaselineRed, "", ""},
		{"go package without a test", goCommand, goBase, files{"other/other.go": "package other\n\nfunc F() {}\n"}, challenge.Unnoticed, "", ""},
		{"go other package only", "go test ./x", files{"go.mod": goModule, "x/x.go": "package x\n", "x/x_test.go": strings.Replace(goTest("X", ""), "package v", "package x", 1), "y/y.go": "package y\n"},
			files{"y/y.go": "package y\n\nfunc F() int { return 1 }\n"}, challenge.NotLoaded, "", ""},
		{"go deleted file", goCommand, files{"go.mod": goModule, "a.go": goAdd, "unused.go": "package v\n\nfunc unused() {}\n", "a_test.go": goTest("A", "")},
			files{"unused.go": deleted}, challenge.Unnoticed, "", ""},
		{"go without any test", goCommand, files{"go.mod": goModule, "a.go": goSubtract}, files{"a.go": goAdd}, challenge.Inconclusive, "", challenge.NoTestsRan},
		{"go tests only", goCommand, goBase, files{"b_test.go": goTest("B", "")}, challenge.NoCodeChange, "", ""},
		{"go comment only", goCommand, goBase, files{"a.go": strings.Replace(goSubtract, "func ", "// Total is explained here.\nfunc ", 1)}, challenge.NoCodeChange, "", ""},
		{"go directive only", goCommand, goBase, files{"a.go": strings.Replace(goSubtract, "func ", "//go:noinline\nfunc ", 1)}, challenge.Unnoticed, "", ""},
		{"python comment only", pythonCommand, pythonBase, files{"total.py": "# Explained here.\n" + pythonBase["total.py"]}, challenge.NoCodeChange, "", ""},
		{"python feature with a real test", pythonCommand, pythonBase,
			files{"total.py": "def total(a, b):\n    return a + b\n", "test_more.py": "import unittest\nimport total\n\n\nclass M(unittest.TestCase):\n    def test_one(self):\n        self.assertEqual(total.total(2, 1), 3)\n"},
			challenge.Supported, "", ""},
		{"python unnoticed change of equal size", pythonCommand, pythonBase, files{"total.py": "def total(a, b):\n    return a + b\n"}, challenge.Unnoticed, "", ""},
		{"python changed expectation", pythonCommand, files{"total.py": "def total(a, b):\n    return a + b\n", "test_total.py": strings.ReplaceAll(pythonBase["test_total.py"], "(2, 0), 2", "(2, 1), 3")},
			files{"total.py": "def total(a, b):\n    return a - b\n", "test_total.py": strings.ReplaceAll(pythonBase["test_total.py"], "(2, 0), 2", "(2, 1), 1")}, challenge.ExpectationsChanged, "", ""},
		{"typescript feature with a real test", bunCommand, bunBase,
			files{"total.ts": "export const total = (a: number, b: number): number => a + b\n", "more.test.ts": "import { expect, test } from 'bun:test'\nimport { total } from './total'\ntest('one', () => expect(total(2, 1)).toBe(3))\n"},
			challenge.Supported, "", ""},
		{"typescript unnoticed", bunCommand, bunBase, files{"total.ts": "export const total = (a: number, b: number): number => a + b\n"}, challenge.Unnoticed, "", ""},
		{"typescript not loaded", bunCommand, bunBase, files{"unused.ts": "export const unused = 1\n"}, challenge.NotLoaded, "", ""},
		{"shell feature with a real test", shellCommand, shellBase,
			files{"total.sh": "echo $(($1 + $2))\n", "test.sh": shellBase["test.sh"] + "test \"$(sh total.sh 2 1)\" = 3\n"}, challenge.Supported, "", ""},
		{"shell unnoticed", shellCommand, shellBase, files{"total.sh": "echo $(($1 + $2))\n"}, challenge.Unnoticed, "", ""},
		{"rust file with its own tests", shellCommand, shellBase,
			files{"lib.rs": "fn a() {}\n#[cfg(test)]\nmod tests {}\n"}, challenge.NotLoaded, "", ""},
		{"rust file with its own tests, noticed", "sh test.sh", files{"lib.rs": "fn a() {}\n#[cfg(test)]\nmod tests {}\n", "test.sh": "grep -q 'fn a' lib.rs\n"},
			files{"lib.rs": "fn a() { b() }\nfn b() {}\n#[cfg(test)]\nmod tests { }\n", "test.sh": "grep -q '{ b() }' lib.rs && grep -q 'fn b' lib.rs\n"}, challenge.Supported, "", ""},
		{"flaky test", shellCommand, files{"total.sh": "echo 1\n", "test.sh": "count=$(cat .git/runs 2>/dev/null || echo 0)\necho $((count + 1)) > .git/runs\ntest \"$(sh total.sh)\" = 2 || test $((count % 2)) = 0\n"},
			files{"total.sh": "echo 2\n"}, challenge.Inconclusive, "", challenge.ReasonUnstable},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if program, _, _ := strings.Cut(test.command, " "); program != "sh" {
				if _, err := exec.LookPath(program); err != nil {
					t.Skipf("%s is not installed", program)
				}
			}
			project := newProject(t, test.command, test.base)
			project.write(test.change)
			project.prove()
			before := project.fingerprint()
			report := project.challenge(Options{})
			project.expect(report, test.result, test.reason)
			if test.also != "" && !slices.Contains(report.Also, test.also) || test.also == "" && len(report.Also) > 0 {
				t.Errorf("also = %v, want %q", report.Also, test.also)
			}
			if after := project.fingerprint(); after != before {
				t.Errorf("the repository changed\nbefore %s\nafter  %s", before, after)
			}
			project.expectNoCopy()
		})
	}
}

// fingerprint covers every byte of the repository except what Reconc owns.
func (p *project) fingerprint() string {
	p.t.Helper()
	return p.sh("find . -path ./.reconc -prune -o -type f -print0 | LC_ALL=C sort -z | xargs -0 shasum | shasum; git stash list | shasum; git for-each-ref | shasum")
}

func (p *project) expectNoCopy() {
	p.t.Helper()
	root, err := agentsession.ResolveRepoRoot(p.root)
	if err != nil {
		p.t.Fatal(err)
	}
	directory, _ := retention.ChallengeCopy(retention.ResolveStateRoot(), root)
	if _, err := os.Lstat(directory); !os.IsNotExist(err) {
		p.t.Errorf("the copy %s is still there: %v", directory, err)
	}
}

func TestReceiptAnswersUntilTheQuestionChanges(t *testing.T) {
	t.Parallel()
	project := newProject(t, "sh test.sh", files{"total.sh": "echo 1\n", "test.sh": "sh total.sh\n", "notes.md": "a\n"})
	project.write(files{"total.sh": "echo 2\n"})
	project.prove()
	if report := project.challenge(Options{}); report.Reused {
		t.Fatal("the first challenge used a receipt")
	}
	project.write(files{"notes.md": "b\n"})
	if report := project.challenge(Options{}); !report.Reused || report.Result != challenge.Unnoticed {
		t.Fatalf("a change outside the rule voided the receipt: %+v", report)
	}
	if report := project.challenge(Options{Refresh: true}); report.Reused {
		t.Fatal("--refresh used the receipt")
	}
	project.write(files{"total.sh": "echo 3\n"})
	if _, err := Run(context.Background(), Options{Repo: project.root}); err == nil || !strings.Contains(err.Error(), "no passing test run") {
		t.Fatalf("changed content was accepted: %v", err)
	}
	project.prove()
	if report := project.challenge(Options{}); report.Reused {
		t.Fatal("the receipt survived a change of the code")
	}
	project.commit("done")
	project.write(files{"total.sh": "echo 4\n"})
	project.prove()
	if report := project.challenge(Options{Base: "HEAD^"}); report.Reused {
		t.Fatal("the receipt survived another base")
	}
}

func TestBaseOrder(t *testing.T) {
	t.Parallel()
	base := files{"total.sh": "echo 1\n", "test.sh": "sh total.sh\n"}
	choose := func(p *project, startHead string) Base {
		p.t.Helper()
		work, err := agentsession.CaptureWorkContent(p.root)
		if err != nil {
			p.t.Fatal(err)
		}
		chosen, err := chooseBase(context.Background(), baseQuestion{root: p.root, startHead: startHead, head: work.State().Head,
			changedSinceHead: func() (bool, error) { return len(work.State().Paths) > 0, nil }})
		if err != nil {
			p.t.Fatal(err)
		}
		return chosen
	}
	for _, test := range []struct {
		name    string
		prepare func(p *project) (startHead, want string)
		source  string
	}{
		{"session start", func(p *project) (string, string) {
			first := p.sh("git rev-parse HEAD")
			p.commit("second")
			p.write(files{"total.sh": "echo 2\n"})
			return first, first
		}, "the start of this session"},
		{"session start that is no ancestor", func(p *project) (string, string) {
			p.commit("second")
			second := p.sh("git rev-parse HEAD")
			p.sh("git reset -q --hard HEAD^ && git commit -q --allow-empty -m other")
			return second, p.sh("git rev-parse HEAD^")
		}, "the parent commit"},
		{"uncommitted change", func(p *project) (string, string) {
			p.write(files{"total.sh": "echo 2\n"})
			return "", p.sh("git rev-parse HEAD")
		}, "the last commit"},
		{"detached with an uncommitted change", func(p *project) (string, string) {
			p.sh("git checkout -q --detach")
			p.write(files{"total.sh": "echo 2\n"})
			return "", p.sh("git rev-parse HEAD")
		}, "the last commit"},
		{"unpushed commits", func(p *project) (string, string) {
			first := p.sh("git rev-parse HEAD")
			p.sh("git branch remote && git branch -q --set-upstream-to=remote")
			p.commit("second")
			p.commit("third")
			return "", first
		}, "the upstream branch"},
		{"nothing to push", func(p *project) (string, string) {
			first := p.sh("git rev-parse HEAD")
			p.commit("second")
			p.sh("git branch remote && git branch -q --set-upstream-to=remote")
			return "", first
		}, "the parent commit"},
		{"first commit", func(*project) (string, string) { return "", "unborn" }, "the empty repository"},
		{"unborn", func(p *project) (string, string) {
			p.sh("git update-ref -d HEAD")
			return "", "unborn"
		}, "the empty repository"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			project := newProject(t, "sh test.sh", base)
			startHead, want := test.prepare(project)
			if got := choose(project, startHead); got.Commit != want || got.Source != test.source {
				t.Fatalf("base = %+v, want %s from %s", got, want, test.source)
			}
		})
	}
	t.Run("shallow clone", func(t *testing.T) {
		t.Parallel()
		origin := newProject(t, "sh test.sh", base)
		origin.commit("second")
		clone := &project{t: t, root: filepath.Join(t.TempDir(), "clone")}
		origin.sh("git clone -q --depth 1 --no-local 'file://" + origin.root + "' '" + clone.root + "'")
		clone.sh("git branch -q --unset-upstream")
		_, err := chooseBase(context.Background(), baseQuestion{root: clone.root, head: clone.sh("git rev-parse HEAD"),
			changedSinceHead: func() (bool, error) { return false, nil }})
		if err == nil || !strings.Contains(err.Error(), "shallow") {
			t.Fatalf("a missing parent was not reported: %v", err)
		}
	})
}

func TestUnbornRepositoryIsChallenged(t *testing.T) {
	t.Parallel()
	project := newProject(t, "sh test.sh", files{"total.sh": "echo 1\n", "test.sh": "test \"$(sh total.sh)\" = 1\n"})
	project.sh("git update-ref -d HEAD")
	project.prove()
	report := project.challenge(Options{})
	project.expect(report, challenge.Supported, "")
}

func TestLinkedWorktreeAndSubmoduleStayUntouched(t *testing.T) {
	t.Parallel()
	source := files{"total.sh": "echo 1\n", "test.sh": "git status --porcelain >/dev/null && git add -A && git update-ref refs/heads/made HEAD\nsh total.sh\n"}
	t.Run("worktree", func(t *testing.T) {
		t.Parallel()
		main := newProject(t, "sh test.sh", source)
		linked := &project{t: t, root: filepath.Join(t.TempDir(), "linked"), command: "sh test.sh"}
		main.sh("git worktree add -q -b side '" + linked.root + "'")
		if _, err := compiler.CompileRepoPolicy(linked.root, "test"); err != nil {
			t.Fatal(err)
		}
		linked.write(files{"total.sh": "echo 2\n"})
		linked.proveWithout()
		before := main.fingerprint()
		linked.expect(linked.challenge(Options{}), challenge.Unnoticed, "")
		if after := main.fingerprint(); after != before {
			t.Error("the challenge of a linked worktree changed the main repository")
		}
	})
	t.Run("submodule", func(t *testing.T) {
		t.Parallel()
		module := newProject(t, "sh test.sh", source)
		outer := newProject(t, "sh test.sh", files{"test.sh": "true\n"})
		outer.sh("git -c protocol.file.allow=always submodule --quiet add '" + module.root + "' sub")
		inner := &project{t: t, root: filepath.Join(outer.root, "sub"), command: "sh test.sh"}
		if _, err := compiler.CompileRepoPolicy(inner.root, "test"); err != nil {
			t.Fatal(err)
		}
		inner.write(files{"total.sh": "echo 2\n"})
		inner.proveWithout()
		before := outer.fingerprint()
		inner.expect(inner.challenge(Options{}), challenge.Unnoticed, "")
		if after := outer.fingerprint(); after != before {
			t.Error("the challenge of a submodule changed the outer repository")
		}
	})
}

// proveWithout records a passing run without starting the command, for tests
// whose command changes the Git state of the directory it runs in.
func (p *project) proveWithout() {
	p.t.Helper()
	binding, err := agentsession.CaptureCommandExecution(p.root)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := agentsession.RecordCommandOutcome(binding, p.command, "success", 0); err != nil {
		p.t.Fatal(err)
	}
}

func TestPolicyBelowTheCheckoutRoot(t *testing.T) {
	t.Parallel()
	outer := newProject(t, "true", files{"shared.txt": "1\n", "part/total.sh": "echo 1\n", "part/test.sh": "test \"$(sh total.sh)\" = \"$(cat ../shared.txt)\"\n",
		"part/.reconc.yml": "rules:\n  - id: tests\n    kind: require_command_success\n    mode: block\n    message: m\n    when_paths: [\"**/*.sh\"]\n    commands: [sh test.sh]\n"})
	part := &project{t: t, root: filepath.Join(outer.root, "part"), command: "sh test.sh"}
	if _, err := compiler.CompileRepoPolicy(part.root, "test"); err != nil {
		t.Fatal(err)
	}
	outer.commit("compiled")
	part.write(files{"total.sh": "printf '1\\n'\n"})
	part.prove()
	part.expect(part.challenge(Options{}), challenge.Unnoticed, "")
}

func TestTestThatLeavesTheCopy(t *testing.T) {
	t.Parallel()
	project := newProject(t, "sh test.sh", files{"total.sh": "echo 1\n", "extra.sh": "true\n", "test.sh": "sh total.sh\nsh extra.sh\n"})
	for _, tc := range []struct {
		name   string
		result challenge.Result
		reason challenge.Reason
	}{
		{"written.txt", challenge.Unnoticed, ""},
		// The rule covers this one, so the answer is about another content.
		{"written.json", challenge.Inconclusive, challenge.RepositoryChanged},
	} {
		outside := filepath.Join(project.root, tc.name)
		project.write(files{"total.sh": "echo 2\n", "extra.sh": "echo x >> '" + outside + "'\n", "test.sh": "sh total.sh\nsh extra.sh\n"})
		project.proveWithout()
		report := project.challenge(Options{})
		project.expect(report, tc.result, tc.reason)
		if !slices.Equal(report.Interfering, []string{tc.name}) {
			t.Errorf("interfering = %v", report.Interfering)
		}
	}
}

func TestAbsolutePathIntoTheOriginalIsNotLoaded(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not installed")
	}
	// An editable install puts the original source directory on the path.
	project := newProject(t, "sh test.sh", files{"src/total.py": "def total(a, b):\n    return a - b\n", "test.sh": "true\n"})
	project.write(files{
		"src/total.py":     "def total(a, b):\n    return a + b\n",
		"tests/install.sh": "PYTHONPATH='" + project.root + "/src' PYTHONDONTWRITEBYTECODE=1 python3 -c 'import total; assert total.total(2, 1) == 3'\n",
		"test.sh":          "sh tests/install.sh\n",
	})
	project.proveWithout()
	project.expect(project.challenge(Options{}), challenge.NotLoaded, "")
}

func TestBudgetEndsEveryProcess(t *testing.T) {
	t.Parallel()
	marker := "reconc-budget-" + filepath.Base(t.TempDir())
	project := newProject(t, "sh test.sh", files{"total.sh": "sleep 300 & sleep 300\n", "test.sh": "sh total.sh # " + marker + "\n"})
	project.write(files{"total.sh": "true\n"})
	project.prove()
	started := time.Now()
	report := project.challenge(Options{Budget: 2 * time.Second})
	project.expect(report, challenge.Inconclusive, challenge.BudgetReached)
	if elapsed := time.Since(started); elapsed > 8*time.Second {
		t.Errorf("a budget of 2 s took %s", elapsed)
	}
	if report.Cells.NewNew.Outcome != challenge.Green {
		t.Errorf("the finished combination is lost: %+v", report.Cells)
	}
	project.expectNoCopy()
}

func TestParallelChallengesOfOneRepository(t *testing.T) {
	t.Parallel()
	project := newProject(t, "sh test.sh", files{"total.sh": "echo 1\n", "test.sh": "test \"$(sh total.sh)\" = 2\n"})
	project.write(files{"total.sh": "echo 2\n"})
	project.prove()
	results := make(chan error, 3)
	for range cap(results) {
		go func() {
			report, err := Run(context.Background(), Options{Repo: project.root, Refresh: true})
			if err == nil && report.Result != challenge.Supported {
				err = &unexpectedResult{report}
			}
			results <- err
		}()
	}
	for range cap(results) {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	project.expectNoCopy()
}

type unexpectedResult struct{ report Report }

func (err *unexpectedResult) Error() string {
	return string(err.report.Result) + " " + string(err.report.Reason) + " " + err.report.Explanation
}

func TestVersionsReturnEveryByte(t *testing.T) {
	t.Parallel()
	project := newProject(t, "true", files{"crlf.go": "a\r\nb\r\n", "bytes.go": "\xff\xfe\x00x", "last.go": "no newline", "dir": "a file\n"})
	project.sh("ln -s crlf.go link.go && printf '#!/bin/sh\\n' > run.sh && chmod 755 run.sh")
	project.commit("more")
	base := project.sh("git rev-parse HEAD")
	old := project.sh("find . -path ./.git -prune -o -path ./.reconc -prune -o -type f -exec shasum {} + -exec ls -l {} + | awk '{print $1, $NF}' | LC_ALL=C sort; readlink link.go")
	project.sh("ln -sfn bytes.go link.go && chmod 644 run.sh && printf 'c\\n' > crlf.go && printf y > bytes.go && rm last.go dir && mkdir dir && printf z > dir/inner.go")
	present := project.sh("find . -path ./.git -prune -o -path ./.reconc -prune -o -type f -exec shasum {} + -exec ls -l {} + | awk '{print $1, $NF}' | LC_ALL=C sort; readlink link.go")
	changed, err := changedFiles(context.Background(), project.root, base)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := prepareVersions(context.Background(), project.root, filepath.Join(t.TempDir(), "store"), base, changed, func(target string) string { return target })
	if err != nil {
		t.Fatal(err)
	}
	stamp := func() time.Time {
		info, err := os.Lstat(filepath.Join(project.root, "crlf.go"))
		if err != nil {
			t.Fatal(err)
		}
		return info.ModTime().Truncate(time.Second)
	}
	last := stamp()
	state := func() string {
		return project.sh("find . -path ./.git -prune -o -path ./.reconc -prune -o -type f -exec shasum {} + -exec ls -l {} + | awk '{print $1, $NF}' | LC_ALL=C sort; readlink link.go || true")
	}
	for _, step := range []struct {
		wanted version
		want   string
	}{{newVersion, present}, {oldVersion, old}, {unreadableVersion, ""}, {oldVersion, old}, {newVersion, present}} {
		if err := kept.put(func(string) content { return content{version: step.wanted} }); err != nil {
			t.Fatal(err)
		}
		if present := stamp(); step.wanted != newVersion && !present.After(last) {
			t.Fatalf("content %d kept the second %s of the version before", step.wanted, last)
		} else {
			last = present
		}
		if got := state(); step.want != "" && got != step.want {
			t.Fatalf("content %d differs\ngot\n%s\nwant\n%s", step.wanted, got, step.want)
		}
	}
}

func TestPlainCopyKeepsContentModesAndLinks(t *testing.T) {
	t.Parallel()
	source, target := t.TempDir(), filepath.Join(t.TempDir(), "copy")
	setup := exec.Command("sh", "-c", "mkdir -p a/b && printf x > a/b/f && chmod 751 a/b/f && ln -s ../f a/l && mkfifo a/p && mkdir ro && printf y > ro/z && chmod 555 ro && touch -t 202001010000 a/b/f a/b")
	setup.Dir = source
	if output, err := setup.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, output)
	}
	t.Cleanup(func() {
		if err := retention.RemoveTree(target); err != nil {
			t.Error(err)
		}
		if err := os.Chmod(filepath.Join(source, "ro"), 0o755); err != nil {
			t.Error(err)
		}
	})
	copier := treeCopier{ctx: context.Background(), target: target}
	if err := copier.copyTree(source); err != nil {
		t.Fatal(err)
	}
	list := func(root string) []byte {
		command := exec.Command("sh", "-c", `find . -type d ! -name . -exec ls -ld {} + | awk '{print $1, $NF}'; find . -type f -exec ls -l {} + | awk '{print $1, $5, $6, $7, $8, $9}'; readlink a/l`)
		command.Dir = root
		output, err := command.Output()
		if err != nil {
			t.Fatal(err)
		}
		return output
	}
	if want, got := list(source), list(target); !bytes.Equal(want, got) {
		t.Fatalf("copy differs\n%s\n%s", want, got)
	}
}

func TestKilledChallengeLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	pause := filepath.Join(t.TempDir(), "pause")
	project := newProject(t, "sh test.sh", files{"total.sh": "echo 1\n", "test.sh": "if test -e '" + pause + "'; then echo $$ > '" + pause + "'; sleep 300; fi\nsh total.sh\n"})
	project.write(files{"total.sh": "echo 2\n"})
	project.prove()
	before := project.fingerprint()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	kill := func(ready func() bool) {
		child := exec.Command(executable)
		child.Env = append(os.Environ(), childRepository+"="+project.root)
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(20 * time.Second); !ready(); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Error("the challenge did not reach the phase")
				break
			}
		}
		if err := child.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Fatal(err)
		}
		// The child was killed, so its exit status carries no information.
		_, _ = child.Process.Wait()
	}
	for _, delay := range []time.Duration{20, 60, 120, 200, 300} {
		started := time.Now()
		kill(func() bool { return time.Since(started) > delay*time.Millisecond })
	}
	if err := os.WriteFile(pause, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var runner []byte
	kill(func() bool {
		runner, _ = os.ReadFile(pause)
		return bytes.HasSuffix(runner, []byte("\n"))
	})
	alive := func() bool { return exec.Command("kill", "-0", strings.TrimSpace(string(runner))).Run() == nil }
	for deadline := time.Now().Add(5 * time.Second); alive() && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
	}
	if alive() {
		t.Error("the test command outlived the killed challenge")
	}
	root, err := agentsession.ResolveRepoRoot(project.root)
	if err != nil {
		t.Fatal(err)
	}
	directory, _ := retention.ChallengeCopy(retention.ResolveStateRoot(), root)
	if _, err := os.Lstat(directory); err != nil {
		t.Fatalf("the fixture left no copy to clean: %v", err)
	}
	if report := retention.Run(retention.Options{RepoRoot: root, Policy: retention.DefaultPolicy(), TempRoot: t.TempDir()}); len(report.Errors) > 0 {
		t.Fatal(report.Errors)
	}
	project.expectNoCopy()
	if after := project.fingerprint(); after != before {
		t.Error("a killed challenge changed the repository")
	}
	if err := os.Remove(pause); err != nil {
		t.Fatal(err)
	}
	project.expect(project.challenge(Options{}), challenge.Unnoticed, "")
}
