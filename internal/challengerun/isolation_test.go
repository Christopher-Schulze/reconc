//go:build !windows

package challengerun

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/challenge"
)

// A directory of the repository was moved away and replaced by a link. The
// copy holds the same link, so its paths lead to the user's files.
func TestFilesBehindALinkStayUntouched(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, directory string
		base            files
		result          challenge.Result
		reason          challenge.Reason
	}{
		{"the rule covers the link", "lib.sh", files{"lib.sh/a.sh": "echo old\n"}, challenge.Unnoticed, ""},
		{"the rule does not cover the link", "lib", files{"lib/a.sh": "echo old\n"}, challenge.Inconclusive, challenge.CopyUnavailable},
		{"code and tests behind it", "lib.sh", files{"lib.sh/a.sh": "echo old\n", "lib.sh/a_test.sh": "echo old\n"}, challenge.Inconclusive, challenge.CopyUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			outside := filepath.Join(t.TempDir(), "away")
			test.base["test.sh"] = "test -f " + test.directory + "/a.sh\n"
			project := newProject(t, "sh test.sh", test.base)
			project.sh("mv " + test.directory + " '" + outside + "' && ln -s '" + outside + "' " + test.directory + " && for file in " + test.directory + "/*; do echo unsaved > $file; done")
			project.prove()
			before := project.sh("cd '" + outside + "' && grep . *")
			for _, detail := range []bool{false, true} {
				report := project.challenge(Options{Detail: detail, Refresh: true})
				if after := project.sh("cd '" + outside + "' && grep . *"); after != before {
					t.Fatalf("detail %t changed files outside of the copy\nbefore\n%s\nafter\n%s", detail, before, after)
				}
				project.expect(report, test.result, test.reason)
				project.expectNoCopy()
			}
		})
	}
}

func TestALinkIntoTheRepositoryLeadsIntoTheCopy(t *testing.T) {
	t.Parallel()
	for name, link := range map[string]func(*testing.T, string) string{
		"real path":                 func(_ *testing.T, real string) string { return real },
		"path through another link": aliasOf,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			project := newProject(t, "sh test.sh", files{"real/a.sh": "echo 1\n", "test.sh": "true\n"})
			root, err := filepath.EvalSymlinks(project.root)
			if err != nil {
				t.Fatal(err)
			}
			project.sh("ln -s '" + link(t, root) + "/real' link")
			project.commit("link")
			project.write(files{"real/a.sh": "echo 2\n", "test.sh": "test \"$(sh link/a.sh)\" = 2\n"})
			project.prove()
			before := project.fingerprint()
			project.expect(project.challenge(Options{}), challenge.Supported, "")
			if project.fingerprint() != before {
				t.Error("the repository changed")
			}
		})
	}
}

func aliasOf(t *testing.T, directory string) string {
	t.Helper()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(directory, alias); err != nil {
		t.Fatal(err)
	}
	return alias
}

func TestOtherSpellingsOfTheOriginalAreMoved(t *testing.T) {
	t.Parallel()
	original, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(original, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sub", filepath.Join(original, "link")); err != nil {
		t.Fatal(err)
	}
	alias, below, other := aliasOf(t, original), aliasOf(t, filepath.Join(original, "sub")), t.TempDir()
	for text, want := range map[string]string{
		alias:                  "/copy",
		alias + "/link/new.go": "/copy/link/new.go",
		below + "/a.go":        "/copy/sub/a.go",
		alias + "-old/a.go":    alias + "-old/a.go",
		other + "/a.go":        other + "/a.go",
		"link/a.go":            "link/a.go",
	} {
		if got := movedPath(original, "/copy", text); got != want {
			t.Errorf("path %q became %q, want %q", text, got, want)
		}
		if got := movedText(original, "/copy", "X='"+text+"' make"); got != "X='"+want+"' make" {
			t.Errorf("command with %q became %q, want %q", text, got, want)
		}
	}
}

func TestWhatAFailingRunLeavesBehind(t *testing.T) {
	t.Parallel()
	const run = "set -e\nmkdir out\n. ./a.sh\n. ./b.sh\ntest \"$A\" = 2\n"
	for _, test := range []struct {
		name, script string
		result       challenge.Result
		reason       challenge.Reason
	}{
		{"cleans up only after success", run + "rmdir out\n", challenge.Inconclusive, challenge.ReasonUnstable},
		{"always cleans up", "trap 'rmdir out' EXIT\n" + run, challenge.PartlyUnnoticed, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			project := newProject(t, "sh test.sh", files{"test.sh": test.script, "a.sh": "A=1\n", "b.sh": "B=1\nC=1\n"})
			project.write(files{"a.sh": "A=2\n", "b.sh": "B=2\nC=2\n"})
			project.prove()
			project.expect(project.challenge(Options{Detail: true}), test.result, test.reason)
		})
	}
}

func TestAnInconclusiveRunRemovesNoFinding(t *testing.T) {
	t.Parallel()
	project := newProject(t, "sh test.sh", files{"test.sh": "test ! -e .git/broken && sh -n a.sh\n", "a.sh": "A=1\n"})
	project.write(files{"a.sh": "A=2\n"})
	project.prove()
	short := Options{Refresh: true, Budget: time.Millisecond}
	project.expect(project.challenge(short), challenge.Inconclusive, challenge.BudgetReached)
	if stored := project.stored(); len(stored) != 0 {
		t.Fatalf("a budget of 1 ms was recorded: %v", stored)
	}
	project.expect(project.challenge(Options{}), challenge.Unnoticed, "")
	project.expect(project.challenge(short), challenge.Inconclusive, challenge.BudgetReached)
	project.sh("touch .git/broken")
	project.expect(project.challenge(Options{Refresh: true}), challenge.Inconclusive, challenge.NotReproduced)
	if stored := project.stored(); !slices.Equal(stored, []challenge.Result{challenge.Unnoticed}) {
		t.Fatalf("recorded results = %v", stored)
	}
	if again := project.challenge(Options{}); !again.Reused || again.Result != challenge.Unnoticed {
		t.Fatalf("the finding is gone: %+v", again)
	}
}

func (p *project) stored() []challenge.Result {
	p.t.Helper()
	root, err := filepath.EvalSymlinks(p.root)
	if err != nil {
		p.t.Fatal(err)
	}
	receipts, err := challenge.Load(root, time.Now())
	if err != nil {
		p.t.Fatal(err)
	}
	var results []challenge.Result
	for _, receipt := range receipts {
		results = append(results, receipt.Result)
	}
	return results
}

func TestAFileThatBecomesALinkIsOnePart(t *testing.T) {
	t.Parallel()
	project := newProject(t, "sh test.sh", files{"test.sh": "grep -q B=2 b.sh\n", "b.sh": "B=1\n", "c.sh": "C=1\n", "t.sh": "T=1\n"})
	project.sh("ln -s t.sh a.sh")
	project.commit("link")
	project.sh("rm a.sh")
	project.write(files{"a.sh": "A=1\nA=2\nA=3\n", "b.sh": "B=2\n", "c.sh": "C=2\n"})
	project.prove()
	report := project.challenge(Options{Detail: true})
	project.expect(report, challenge.PartlyUnnoticed, "")
	want := []string{"a.sh:1-3 file 3 not_loaded", "b.sh:1-1 hunk 1 noticed", "c.sh:1-1 hunk 1 not_loaded"}
	if got := describe(report.Detail.Parts); !slices.Equal(got, want) {
		t.Errorf("parts %q, want %q", got, want)
	}
}

func TestAFileThatBecomesADirectory(t *testing.T) {
	t.Parallel()
	project := newProject(t, "sh test.sh", files{"test.sh": "grep -q B=2 b.sh\n", "a.sh": "A=1\n", "b.sh": "B=1\n"})
	project.sh("rm a.sh && mkdir a.sh")
	project.write(files{"a.sh/inner.sh": "A=1\n", "b.sh": "B=2\n"})
	project.prove()
	report := project.challenge(Options{Detail: true})
	project.expect(report, challenge.PartlyUnnoticed, "")
	want := []string{"a.sh/inner.sh:1-1 file 1 not_loaded", "a.sh:1-0 file 1 not_checkable", "b.sh:1-1 hunk 1 noticed"}
	if got := describe(report.Detail.Parts); !slices.Equal(got, want) {
		t.Errorf("parts %q, want %q", got, want)
	}
}

// Git LFS is usually set up in the user's own Git configuration, which the
// commands in the copy do not read.
func TestAFilterOfTheUserLeavesTheCopyUsable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[filter \"swap\"]\n\tclean = tr a-z A-Z\n\tsmudge = tr A-Z a-z\n\trequired = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	project := newProject(t, "sh test.sh", files{".gitattributes": "m.json filter=swap\n", "m.json": "content\n", "test.sh": "grep -q B= b.sh\n", "b.sh": "B=1\n"})
	if stored := project.sh("git show HEAD:m.json"); stored != "CONTENT" {
		t.Fatalf("the filter did not run: %q", stored)
	}
	// Git takes a file for unchanged by its times, but not in the copy.
	project.sh("touch -t 202001010000 m.json && git add m.json && test -z \"$(git status --short)\"")
	project.write(files{"b.sh": "B=2\n"})
	project.prove()
	project.expect(project.challenge(Options{}), challenge.Unnoticed, "")
}

func TestABuildCheckWithAnAbsolutePathRunsInTheCopy(t *testing.T) {
	t.Parallel()
	project := newProject(t, "sh test.sh", files{"a.sh": "A=1\n", "test.sh": "grep -q A= a.sh\n"})
	project.write(files{"a.sh": "A=2\n"})
	project.prove()
	root, err := filepath.EvalSymlinks(project.root)
	if err != nil {
		t.Fatal(err)
	}
	project.expect(project.challenge(Options{Detail: true, Build: "touch '" + root + "/built.sh'"}), challenge.Unnoticed, "")
	if _, err := os.Lstat(filepath.Join(root, "built.sh")); !os.IsNotExist(err) {
		t.Fatalf("the build check ran in the repository: %v", err)
	}
}

func TestMovedText(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"cd /a/repo && make":     "cd /copy && make",
		"sh '/a/repo/test.sh'":   "sh '/copy/test.sh'",
		"X=/a/repo:/a/repo/bin":  "X=/copy:/copy/bin",
		"sh /a/repo-old/test.sh": "sh /a/repo-old/test.sh",
		"sh /a/repo2 /a/repo":    "sh /a/repo2 /copy",
		"sh /b/a/repo/test.sh":   "sh /b/a/repo/test.sh",
		"open file:///a/repo/x":  "open file:///copy/x",
		"make":                   "make",
	} {
		if got := movedText("/a/repo", "/copy", text); got != want {
			t.Errorf("%q became %q, want %q", text, got, want)
		}
	}
}

func TestWhiteSpaceInsideARawStringIsAChange(t *testing.T) {
	t.Parallel()
	const source = "package v\n\nconst Text = `\n  a\n// b\n`\n"
	project := newProject(t, "go test ./...", files{"go.mod": goModule, "a.go": source, "a_test.go": goTest("A", "\t_ = Text")})
	for name, changed := range map[string]string{"indentation": strings.Replace(source, "  a", "    a", 1), "comment sign": strings.Replace(source, "// b", "// c", 1)} {
		project.write(files{"a.go": changed})
		project.prove()
		if report := project.challenge(Options{}); report.Result != challenge.Unnoticed {
			t.Errorf("%s: %s %s", name, report.Result, report.Reason)
		}
	}
}
