package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"reconc.dev/reconc/internal/runtime/agentsession"
)

const redCheck = "#!/bin/sh\ngrep -rqs BROKEN src && exit 1\nexit 0\n"

// A changed link is the link. Its target may be missing, outside of the
// repository, or under another rule.
func TestAChangedLinkIsJudgedAsItself(t *testing.T) {
	for _, test := range []struct {
		name, setup string
		asks        bool
	}{
		{"missing target", "ln -s nowhere notes.link", false},
		{"editor lock file in scope", "ln -s me@host.1:2 'src/.#a.txt'", true},
		{"directory outside of the repository", "ln -s / node_modules", false},
		{"loop", "ln -s loop loop", false},
		{"link in scope to a file outside of it", "ln -s ../notes.md src/link", true},
		{"file in scope replaced by such a link", "rm src/a.txt && ln -s ../notes.md src/a.txt", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			lab := newContentLab(t)
			lab.sh(test.setup)
			lab.expect(!test.asks)
			lab.bash(contentCheck, nil)
			lab.expect(true)
		})
	}
	t.Run("the command that removes a broken link runs", func(t *testing.T) {
		lab := newContentLab(t)
		lab.sh("ln -s nowhere src/link")
		lab.bash("rm src/link", nil)
		lab.expect(true)
	})
}

func TestAResumedSessionStartsWithoutTheOldReport(t *testing.T) {
	lab := newContentLab(t)
	lab.edit("src/a.txt", "edited\n")
	lab.bash(contentCheck, nil)
	lab.expect(true)
	lab.end("prompt_input_exit")
	lab.startAs("one", "resume")
	if text, done := lab.doneText(); !done {
		t.Fatalf("done after a resume:\n%s", text)
	}
	lab.expect(true)
}

// `git diff` warns about line endings that the next checkout would change.
func TestLineEndingWarningsDoNotStopTheComparison(t *testing.T) {
	lab := newContentLab(t)
	lab.sh("printf '* text=auto\\n' > .gitattributes && git add -A && git commit -qm attributes")
	lab.startAs("two", "startup")
	lab.sh("printf more >> notes.md && git commit -qam notes && printf 'BROKEN\\r\\nx\\r\\n' > src/a.txt")
	lab.expect(false)
	lab.bash(contentCheck, nil)
	lab.expect(true)
	lab.sh("printf more >> notes.md && git commit -qm notes notes.md")
	lab.expect(true)
}

func TestAFileGitStoppedTrackingKeepsItsProof(t *testing.T) {
	for _, change := range []string{"git rm -q --cached src/new.txt", "git reset -q HEAD~1"} {
		lab := newContentLab(t)
		lab.sh("printf new > src/new.txt && git add -A && git commit -qm new")
		lab.exec()
		lab.sh(change)
		if text, done := lab.doneText(); !done {
			t.Errorf("%s:\n%s", change, text)
		}
		lab.sh("printf other > src/new.txt")
		if text, done := lab.doneText(); done {
			t.Errorf("%s and an edit:\n%s", change, text)
		}
	}
}

// `reconc init` writes patterns for files. Git names a submodule as one path.
func TestAPatternForFilesCoversASubmodule(t *testing.T) {
	lab := newContentLabWithPolicy(t, `rules:
  - id: checked
    kind: require_command_success
    mode: block
    when_paths: ["**/*.txt"]
    commands: ["sh check.sh"]
    message: run the check
`)
	library := t.TempDir()
	lab.sh(fmt.Sprintf("cd %q && git init -q && printf ok > l.txt && git add -A && git -c user.name=t -c user.email=t@example.com commit -qm l", library))
	lab.sh(fmt.Sprintf("git -c protocol.file.allow=always submodule add -q %q src/sub && git add -A && git commit -qm sub", library))
	lab.startAs("two", "startup")
	lab.edit("src/sub/l.txt", "edited\n")
	lab.expect(false)
	lab.bash(contentCheck, nil)
	lab.expect(true)
	lab.sh("printf again > src/sub/l.txt")
	lab.expect(false)
}

func TestGitFilesOfANestedRepositoryAreNoContent(t *testing.T) {
	lab := newContentLab(t)
	lab.sh("mkdir src/nested && cd src/nested && git init -q && printf n > n.txt && git add -A && git -c user.name=t -c user.email=t@example.com commit -qm n")
	lab.bash(contentCheck, nil)
	lab.expect(true)
	lab.sh("touch src/nested/n.txt && git -C src/nested update-index --refresh && git -C src/nested tag seen")
	lab.expect(true)
	lab.sh("printf other > src/nested/n.txt")
	lab.expect(false)
}

func TestTheUsersGitConfigurationDecidesWhatIsChanged(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[core]\n\texcludesFile = ~/.ignored\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ignored"), []byte(".DS_Store\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lab := newContentLab(t)
	t.Setenv("HOME", home)
	lab.edit("src/a.txt", "edited\n")
	lab.bash(contentCheck, nil)
	lab.sh("printf x > src/.DS_Store && git add src/a.txt")
	lab.expect(true)
	if stdout, stderr, code := runWithStdin(t, "", "exec", lab.repo, "--staged", "--shell", "--", contentCheck); code != 0 {
		t.Errorf("exec --staged: %d %s %s", code, stdout, stderr)
	}
	if stdout, stderr, code := runWithStdin(t, "", "ci", lab.repo, "--staged"); code != 0 {
		t.Errorf("ci --staged: %d %s %s", code, stdout, stderr)
	}
}

func TestRangeGateJudgesTheCommit(t *testing.T) {
	ci := func(lab *contentLab, arguments ...string) int {
		_, _, code := runWithStdin(lab.t, "", append([]string{"ci", lab.repo}, arguments...)...)
		return code
	}
	lab := newContentLab(t)
	lab.write("check.sh", redCheck)
	lab.sh("git commit -qam check && git tag base && printf BROKEN > src/a.txt && git commit -qam broken && printf fixed > src/a.txt")
	lab.exec()
	if ci(lab, "--base", "base") != 2 {
		t.Error("a fix that is only in the worktree proved a broken commit")
	}
	lab.sh("git commit -qam fixed && printf later > src/b.txt")
	if ci(lab, "--base", "base") != 0 {
		t.Error("a later edit took the proof of the commit")
	}
	lab.sh("git checkout -q src/b.txt && git checkout -q -b other base && printf BROKEN > src/b.txt && git commit -qam other && git checkout -q -")
	if ci(lab, "--base", "base", "--head", "other") != 2 {
		t.Error("a run on this branch proved another one")
	}
}

func TestCommitGateAsksOnlyForTriggeredRules(t *testing.T) {
	lab := newContentLab(t)
	lab.sh("printf more >> notes.md && git add notes.md && printf edited > src/a.txt && printf scratch > scratch.txt")
	if _, stderr, code := runWithStdin(t, "", "ci", lab.repo, "--staged"); code != 0 {
		t.Errorf("a commit no rule asks about: %d %s", code, stderr)
	}
	lab.sh("git add src/a.txt")
	if output, passed := lab.commitCheck(); passed || !strings.Contains(output, "checked") || strings.Contains(output, "scratch.txt") {
		t.Errorf("a commit in the scope of a rule, passed %t:\n%s", passed, output)
	}
	lab.exec()
	if output, passed := lab.commitCheck(); !passed {
		t.Errorf("a commit after the run of its rule:\n%s", output)
	}
}

// A command proxy such as RTK rewrites the text of the call the host runs.
func TestARewrittenCommandIsBoundToContent(t *testing.T) {
	lab := newContentLab(t)
	lab.edit("src/a.txt", "edited\n")
	fields := map[string]any{"tool_name": "Bash", "tool_use_id": "one-call", "tool_input": map[string]any{"command": contentCheck}}
	if _, stderr, code := lab.hook("claude-pre-tool-use", "PreToolUse", fields); code != 0 {
		t.Fatal(stderr)
	}
	fields["tool_input"] = map[string]any{"command": "rtk " + contentCheck}
	fields["tool_response"] = map[string]any{"stdout": "", "stderr": "", "interrupted": false}
	if _, stderr, code := lab.hook("claude-post-tool-use", "PostToolUse", fields); code != 0 {
		t.Fatal(stderr)
	}
	lab.expect(true)
	lab.bash("printf broken > src/a.txt", nil)
	lab.expect(false)
	lab.sh("printf 'edited\\n' > src/a.txt")
	lab.startAs("two", "startup")
	lab.expect(true)
}

func TestVerifiedWorkOutlivesItsReceipt(t *testing.T) {
	lab := newContentLab(t)
	lab.edit("src/a.txt", "edited\n")
	lab.bash(contentCheck, nil)
	lab.expect(true)
	receipts, err := filepath.Glob(filepath.Join(os.Getenv(agentsession.StateRootEnv), "*", "*", "worktree-proofs", "*.json"))
	if err != nil || len(receipts) == 0 {
		if receipts, err = filepath.Glob(filepath.Join(os.Getenv(agentsession.StateRootEnv), "*", "worktree-proofs", "*.json")); err != nil || len(receipts) == 0 {
			t.Fatalf("no receipt found: %v", err)
		}
	}
	for _, receipt := range receipts {
		if err := os.Remove(receipt); err != nil {
			t.Fatal(err)
		}
	}
	if stop := lab.stopText(); strings.Contains(stop, `"block"`) {
		t.Errorf("unchanged, verified work was asked about again:\n%s", stop)
	}
	lab.sh("printf more >> src/b.txt")
	if stop := lab.stopText(); !strings.Contains(stop, `"block"`) {
		t.Errorf("a new change passed:\n%s", stop)
	}
}

func TestExecKeepsItsExitCodeWhenTheSessionEnds(t *testing.T) {
	lab := newContentLab(t)
	lab.write("check.sh", "#!/bin/sh\nrm -f \"$SESSION_STATE\"\nexit 0\n")
	lab.sh("git commit -qam check && printf edited > src/a.txt")
	state, err := agentsession.LoadSessionState(lab.repo, "one")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SESSION_STATE", filepath.Join(filepath.Dir(filepath.Dir(state.ReportPath)), "sessions", "one.json"))
	lab.exec()
	if text, done := lab.doneText(); !done {
		t.Errorf("the receipt of the run is missing:\n%s", text)
	}
}

func TestAFileThatCannotBeBoundIsNamed(t *testing.T) {
	lab := newContentLab(t)
	lab.edit("src/a.txt", "edited\n")
	lab.bash(contentCheck, nil)
	for _, path := range []string{"demo.mov", "src/demo.bin"} {
		full := filepath.Join(lab.repo, path)
		if err := os.WriteFile(full, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(full, 65<<20); err != nil {
			t.Fatal(err)
		}
		text, done := lab.doneText()
		if done || !strings.Contains(text, path) || !strings.Contains(text, "larger than 64 MB") || strings.Contains(text, "while it ran") {
			t.Errorf("done=%t for %s:\n%s", done, path, text)
		}
		if err := os.Remove(full); err != nil {
			t.Fatal(err)
		}
	}
}

func TestACommittedShellEditNeedsItsTest(t *testing.T) {
	lab := newContentLab(t)
	lab.bash(`perl -e 'open(F,">","src/a.txt"); print F "edited"'`, nil)
	lab.bash("git commit -qam work", nil)
	lab.expect(false)
	lab.bash(contentCheck, nil)
	lab.expect(true)

	lab.bash(`perl -e 'open(F,">","src/a.txt"); print F "again"'`, nil)
	lab.bash("git commit -qam work && git commit -q --amend -m better", nil)
	lab.end("prompt_input_exit")
	lab.startAs("one", "resume")
	lab.expect(false)
	lab.bash(contentCheck, nil)
	lab.expect(true)

	// Commits from elsewhere are not work of the session.
	lab.sh("git checkout -q -b theirs && printf theirs > src/b.txt && git commit -qam theirs && git checkout -q -")
	lab.startAs("three", "startup")
	lab.bash("printf mine >> notes.md && git commit -qam notes", nil)
	lab.bash("git merge -q --no-edit theirs", nil)
	lab.expect(true)
}

func TestParallelRunsOnTheSameContentAllCount(t *testing.T) {
	lab := newContentLab(t)
	lab.edit("src/a.txt", "edited\n")
	var group sync.WaitGroup
	failures := make(chan error, 6)
	for range cap(failures) {
		group.Go(func() {
			failures <- Run([]string{"exec", lab.repo, "--shell", "--", contentCheck}, "test", io.Discard, io.Discard)
		})
	}
	group.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Error(err)
		}
	}
	lab.expect(true)
}

// `pytest -v` proves a rule that expects `pytest`, so its failure counts too.
func TestAFailureOfAnEqualSpellingEndsTheSuccess(t *testing.T) {
	lab := newContentLabWithPolicy(t, `rules:
  - id: checked
    kind: require_command_success
    mode: block
    when_paths: ["src/**"]
    commands: ["make test"]
    message: run the check
`)
	lab.sh("printf 'test:\\n\\ttest ! -e fail\\n' > Makefile && printf '.reconc/\\nfail\\n' > .gitignore && git add -A && git commit -qm make")
	lab.edit("src/a.txt", "edited\n")
	lab.bash("make test", nil)
	lab.expect(true)
	lab.sh("touch fail")
	lab.bashFails("make test -s", "failed")
	lab.expect(false)
	lab.sh("rm fail")
	lab.bash("make test -s", nil)
	lab.expect(true)
}

// A host may name a changed file through a link or, where the file system
// ignores it, in another letter case. Its tests are asked for all the same.
func TestAWriteThroughALinkNeedsItsTests(t *testing.T) {
	names := []string{"link/a.txt"}
	lab := newContentLab(t)
	if err := os.Symlink("src", filepath.Join(lab.repo, "link")); err != nil {
		t.Skip(err)
	}
	if _, err := os.Stat(filepath.Join(lab.repo, "SRC", "a.txt")); err == nil {
		names = append(names, "SRC/a.txt")
	}
	lab.sh("git add -A && git commit -qm link")
	for index, name := range names {
		lab.session = fmt.Sprint("through-", index)
		lab.start()
		lab.write("src/a.txt", fmt.Sprint("changed ", index, "\n"))
		fields := map[string]any{
			"tool_name": "apply_patch", "tool_use_id": name,
			"tool_input": map[string]any{"command": "*** Begin Patch\n*** Update File: " + name + "\n@@\n-a\n+b\n*** End Patch"},
		}
		if _, stderr, code := lab.hook("codex-pre-tool-use", "PreToolUse", fields); code != 0 {
			t.Fatalf("pre: %d %s", code, stderr)
		}
		fields["tool_response"] = map[string]any{"success": true}
		if _, stderr, code := lab.hook("codex-post-tool-use", "PostToolUse", fields); code != 0 {
			t.Fatalf("post: %d %s", code, stderr)
		}
		if stdout, stderr, _ := lab.hook("codex-stop", "Stop", map[string]any{"stop_hook_active": false}); !strings.Contains(stdout+stderr, "checked") {
			t.Errorf("%s: Stop passes without the tests: %q %q", name, stdout, stderr)
		}
	}
}

// A package manager or a cache can replace a written directory by a link that
// leads out of the repository. The write stays evidence, and work goes on.
func TestAWrittenDirectoryThatBecomesALinkEndsNoSession(t *testing.T) {
	lab := newContentLab(t)
	lab.edit("src/out/a.txt", "x\n")
	lab.sh("rm -r src/out && ln -s " + t.TempDir() + " src/out")
	for _, command := range []string{"git status", "rm src/out"} {
		fields := map[string]any{"tool_name": "Bash", "tool_use_id": command, "tool_input": map[string]any{"command": command}}
		if _, stderr, code := lab.hook("claude-pre-tool-use", "PreToolUse", fields); code != 0 {
			t.Errorf("%s is refused: %s", command, stderr)
		}
	}
	lab.expect(false)
	lab.bash(contentCheck, nil)
	lab.expect(true)
}
