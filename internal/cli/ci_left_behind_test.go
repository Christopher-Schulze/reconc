package cli

import (
	"bytes"
	"maps"
	"strings"
	"testing"
)

// A commit rarely contains every change of a worktree. What it leaves behind matters where
// a rule asks about it, and nowhere else.
func TestCommitThatLeavesChangesBehind(t *testing.T) {
	const policy = `rules:
  - {id: checked, kind: require_command_success, mode: block, when_paths: ["src/**"], commands: ["sh check.sh"], message: run the check}
  - {id: generated, kind: deny_write, mode: block, paths: ["generated/**"], message: generated}
  - {id: documented, kind: couple_change, mode: block, paths: ["api/**"], when_paths: ["docs/**"], message: document it}
  - {id: linted, kind: require_command, mode: block, when_paths: ["lint/**"], commands: ["sh check.sh"], message: lint it}
  - {id: scripted, kind: require_script, mode: block, when_paths: ["scripted/**"], script: check.sh, message: scripted}
  - {id: both, kind: all_of, mode: block, when_paths: ["both/**"], message: both, checks: [{kind: require_command_success, commands: ["sh check.sh"]}]}
  - {id: reviewed, kind: require_claim, mode: block, when_paths: ["claimed/**"], claims: [reviewed], message: review it}
  - {id: hinted, kind: require_script, mode: warn, when_paths: ["hinted/**"], script: check.sh, message: hinted}
`
	const commit = "git add src/a && "
	for _, test := range []struct {
		name, run string
		// stale leaves out the run of the check after the changes.
		stale bool
		// refusal is empty for a commit that passes.
		refusal []string
	}{
		{name: "an untracked file", run: commit + "echo x > scratch.txt"},
		{name: "a changed file of no rule", run: commit + "echo more >> README"},
		{name: "a deleted file of no rule", run: commit + "rm README"},
		{name: "an untracked source", run: commit + "echo x > src/new", refusal: []string{"checked", "not staged: src/new", "Stage these changes", "Then run: reconc exec "}},
		{name: "a source that Git only knows by name", run: commit + "echo x > src/new && git add -N src/new", refusal: []string{"not staged: src/new"}},
		{name: "a changed source", run: commit + "echo more >> src/b", refusal: []string{"checked", "not staged: src/b"}},
		{name: "a deleted source", run: commit + "rm src/b", refusal: []string{"not staged: src/b"}},
		{name: "a renamed source", run: commit + "mv src/b src/c", refusal: []string{"not staged: src/b, src/c"}},
		{name: "the rest of a source", run: commit + "echo more >> src/a", refusal: []string{"checked", "not staged: src/a", "Stage these changes"}},
		{name: "the rest of a protected file", run: "mkdir generated && echo x > generated/a && git add generated && echo more >> generated/a", refusal: []string{"generated", "Avoid writing"}},
		{name: "the rest of a companion", run: "echo more >> api/a && echo more >> docs/a && git add api docs && rm docs/a", refusal: []string{"documented", "worktree matching the index", "not staged: docs/a"}},
		{name: "the rest of what a claim speaks for", run: "echo more >> claimed/a && git add claimed && echo more >> claimed/a", refusal: []string{"reviewed", "worktree matching the index", "not staged: claimed/a"}},
		{name: "a rule that only warns", run: "echo more >> hinted/a && git add hinted && echo more >> hinted/a && echo x > scratch.txt"},
		{name: "no run", run: commit + "echo x > scratch.txt", stale: true, refusal: []string{"checked", "reconc exec", "sh check.sh"}},
		{name: "a protected file", run: "mkdir generated && echo x > generated/a && git add generated && echo x > scratch.txt", refusal: []string{"generated"}},
		{name: "a companion", run: "echo more >> api/a && git add api && echo more >> docs/a", refusal: []string{"documented"}},
		{name: "a companion that comes along", run: "echo more >> api/a && echo more >> docs/a && git add api docs && echo x > scratch.txt"},
		{name: "a command that ran", run: "echo more >> lint/a && git add lint && echo x > scratch.txt"},
		{name: "a script reads the worktree", run: "echo more >> scripted/a && git add scripted && echo x > scratch.txt", refusal: []string{"scripted", "worktree matching the index", "not staged: scratch.txt"}},
		{name: "a check of several", run: "echo more >> both/a && git add both && echo x > scratch.txt"},
		{name: "a check of several with another file", run: "echo more >> both/a && git add both && echo x > both/new", refusal: []string{"both", "not staged: both/new"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			lab := newContentLabWithPolicy(t, policy)
			lab.sh("for d in src api docs lint scripted both claimed hinted; do mkdir -p $d; echo one > $d/a; done; echo one > src/b; echo one > README; git add -A; git commit -qnm base; echo two > src/a")
			lab.sh(test.run)
			if !test.stale {
				lab.exec()
			}
			output, passed := lab.commitCheck()
			if passed != (len(test.refusal) == 0) {
				t.Fatalf("passed %t:\n%s", passed, output)
			}
			for _, text := range test.refusal {
				if !strings.Contains(output, text) {
					t.Errorf("missing %q:\n%s", text, output)
				}
			}
		})
	}
}

func (lab *contentLab) commitCheck() (output string, passed bool) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"ci", lab.repo, "--staged"}, "test", &stdout, &stderr)
	if err != nil {
		stderr.WriteString(err.Error())
	}
	return stdout.String() + stderr.String(), err == nil
}

// What the refusal says has to lead to a commit.
func TestAdviceForACommitThatLeavesChangesBehind(t *testing.T) {
	setup := func(t *testing.T, behind string) *contentLab {
		lab := newContentLab(t)
		lab.sh("mkdir -p src; echo one > src/a; git add -A; git commit -qnm base; echo two > src/a; git add src/a; echo x > " + behind)
		return lab
	}
	t.Run("run it", func(t *testing.T) {
		lab := setup(t, "scratch.txt")
		if output, passed := lab.commitCheck(); passed || strings.Contains(output, "--staged --shell") || !strings.Contains(output, " --shell -- 'sh check.sh'") {
			t.Fatalf("passed %t:\n%s", passed, output)
		}
		lab.exec()
		if output, passed := lab.commitCheck(); !passed {
			t.Fatalf("after the run:\n%s", output)
		}
	})
	t.Run("stage it", func(t *testing.T) {
		lab := setup(t, "src/new")
		lab.exec()
		if output, passed := lab.commitCheck(); passed {
			t.Fatalf("unstaged:\n%s", output)
		}
		lab.sh("git add src/new")
		if output, passed := lab.commitCheck(); !passed {
			t.Fatalf("staged after the run:\n%s", output)
		}
	})
	t.Run("put it aside", func(t *testing.T) {
		lab := setup(t, "src/new")
		lab.exec()
		lab.sh("git stash push -q --keep-index --include-untracked")
		if output, passed := lab.commitCheck(); passed || !strings.Contains(output, " --staged --shell -- 'sh check.sh'") {
			t.Fatalf("the run saw another file, passed %t:\n%s", passed, output)
		}
		if stdout, stderr, code := runWithStdin(t, "", "exec", lab.repo, "--staged", "--shell", "--", contentCheck); code != 0 {
			t.Fatalf("exec: %s%s", stdout, stderr)
		}
		if output, passed := lab.commitCheck(); !passed {
			t.Fatalf("after the run:\n%s", output)
		}
	})
}

// In a workspace only the packages count whose tests saw the change that stays behind.
func TestCommitOfOnePackageOfAWorkspace(t *testing.T) {
	for behind, passes := range map[string]bool{"p/d/x.js": true, "p/a/x.js": false} {
		files := maps.Clone(workspaceFixtures[0].files)
		for _, source := range []string{"p/a/x.js", "p/c/x.js", "p/d/x.js"} {
			files[source] = "one\n"
		}
		lab, _ := newInitLab(t, files)
		lab.start()
		lab.edit("p/c/x.js", "two\n")
		lab.edit(behind, "two\n")
		lab.hostRun(hostCall{command: workspaceFixtures[0].root})
		lab.sh("git add p/c")
		if output, passed := lab.commitCheck(); passed != passes || !passes && !strings.Contains(output, "not staged: "+behind) {
			t.Errorf("%s stays behind, passed %t:\n%s", behind, passed, output)
		}
	}
}
