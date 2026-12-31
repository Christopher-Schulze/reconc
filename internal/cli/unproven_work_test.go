package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/runtime/agentsession"
)

// newSession takes the repository back to its first commit, runs the commands, and
// starts a session. The reflog counts whole seconds, so both get a clear distance from
// the start.
func (lab *contentLab) newSession(name string, before ...string) {
	lab.t.Helper()
	lab.t.Setenv("GIT_COMMITTER_DATE", fmt.Sprintf("@%d +0000", time.Now().Unix()-60))
	lab.sh("git tag -f base $(git rev-list --max-parents=0 HEAD) >/dev/null && git checkout -q -f -B work base && git clean -q -f src && git branch -q -D f 2>/dev/null; true")
	for _, command := range before {
		lab.sh(command)
	}
	lab.startAs(strings.ReplaceAll(name, " ", "-"), "startup")
	lab.t.Setenv("GIT_COMMITTER_DATE", fmt.Sprintf("@%d +0000", time.Now().Unix()+5))
}

const (
	breakA     = "printf 'broken\n' > src/a.txt"
	brokenOnF  = "git checkout -q -b f && " + breakA + " && git commit -qam broken && git checkout -q work && "
	theirsOnly = "git checkout -q -B other base && printf 'theirs\n' > src/a.txt && git commit -qam theirs && git checkout -q work"
)

// Whatever Git command brings untested work into HEAD, it stays untested.
func TestUntestedCommitsStayUntested(t *testing.T) {
	lab := newContentLab(t)
	for name, commands := range map[string]string{
		"commit":                 breakA + " && git commit -qam broken",
		"fast-forward merge":     brokenOnF + "git merge -q f",
		"merge commit":           brokenOnF + "git merge -q --no-ff --no-edit f",
		"cherry-pick":            brokenOnF + "git cherry-pick f",
		"reset to the branch":    brokenOnF + "git reset -q --keep f",
		"checkout of the branch": brokenOnF + "git checkout -q f",
		"squash":                 brokenOnF + "git merge -q --squash f && git commit -qm squashed",
		"conflict in a rebase": "printf 'ours\n' > src/a.txt && git commit -qam ours && ! git rebase -q other 2>/dev/null && " +
			breakA + " && git add -A && GIT_EDITOR=true git rebase --continue",
	} {
		lab.newSession(name, theirsOnly)
		lab.sh(commands)
		if text, done := lab.doneText(); done {
			t.Errorf("%s: untested work passes: %s", name, text)
		}
		if stop := lab.stopText(); !strings.Contains(stop, `"block"`) {
			t.Errorf("%s: Stop lets untested work go: %s", name, stop)
		}
	}
	lab.bash(contentCheck, nil)
	lab.expect(true)
}

// Work of others that a merge or a checkout brings asks for nothing.
func TestCommitsOfOthersAskForNothing(t *testing.T) {
	lab := newContentLab(t)
	for _, command := range []string{"git merge -q other", "git checkout -q other", "git rebase -q other"} {
		lab.newSession(command, theirsOnly)
		lab.sh(command)
		lab.expect(true)
	}
}

// A passing Stop judged one content. Every other content of the same file is new.
func TestJudgedFilesAreJudgedAgain(t *testing.T) {
	lab := newContentLab(t)
	for name, commands := range map[string]string{
		"changed by a command and committed": breakA + " && git commit -qam broken",
		"new file removed":                   "rm src/new.txt",
		"new file left out of the commit":    "git commit -qam 'without the new file' && rm src/new.txt",
		"one of two files restored":          "git checkout -q -- src/b.txt",
	} {
		lab.newSession(name)
		lab.edit("src/a.txt", name+"\n")
		lab.sh("printf 'edited\n' > src/b.txt && printf 'new\n' > src/new.txt")
		lab.bash(contentCheck, nil)
		if stop := lab.stopText(); strings.Contains(stop, `"block"`) {
			t.Fatalf("%s: tested work is blocked: %s", name, stop)
		}
		lab.sh(commands)
		t.Log(name)
		lab.expect(false)
	}
	lab.bash(contentCheck, nil)
	lab.expect(true)
}

// Who takes everything back has nothing left to test.
func TestTakingEverythingBackNeedsNoTest(t *testing.T) {
	lab := newContentLab(t)
	for name, back := range map[string]string{
		"restored": "git checkout -q -- src && rm src/new.txt",
		"the change from before the session as well": "git checkout -q -- . && rm src/new.txt",
		"reverted": "git add src && git commit -qm work && git revert --no-edit HEAD",
	} {
		lab.newSession(name, "echo changed before the session > notes.md")
		lab.edit("src/a.txt", name+"\n")
		lab.sh("printf 'new\n' > src/new.txt")
		lab.bash(contentCheck, nil)
		lab.expect(true)
		lab.sh(back)
		t.Log(name)
		lab.expect(true)
	}
}

// worktree adds a linked worktree and moves the session into it, as a host does that
// sends no SessionStart for it.
func (lab *contentLab) worktree() (back func()) {
	lab.t.Helper()
	lab.sh("git worktree add -q .claude/worktrees/f -b f && cp -R .reconc .claude/worktrees/f/")
	project := lab.repo
	lab.repo = filepath.Join(project, ".claude", "worktrees", "f")
	return func() { lab.repo = project }
}

func TestAWorktreeWithoutASessionStartIsJudged(t *testing.T) {
	for name, change := range map[string]func(*contentLab){
		"by a command": func(lab *contentLab) { lab.bash(breakA, nil) },
		"by an edit": func(lab *contentLab) {
			lab.bash("ls", nil)
			lab.edit("src/a.txt", "broken\n")
		},
	} {
		for _, committed := range []bool{false, true} {
			t.Run(fmt.Sprint(name, ", committed ", committed), func(t *testing.T) {
				lab := newContentLab(t)
				lab.newSession("one")
				lab.worktree()
				change(lab)
				if committed {
					lab.sh("git commit -qam broken")
				}
				lab.expect(false)
			})
		}
	}
}

func TestUntestedWorkOfAWorktreeStaysUntestedWhereItIsMerged(t *testing.T) {
	for _, one := range []struct {
		spelling string
		removed  bool
	}{{"resolved", false}, {"resolved", true}, {"link", false}, {"link", true}, {"letter case", true}} {
		removed := one.removed
		t.Run(fmt.Sprint(one.spelling, ", removed ", removed), func(t *testing.T) {
			lab := newContentLab(t)
			lab.repo = otherSpelling(t, lab.repo, one.spelling)
			lab.newSession("one")
			back := lab.worktree()
			lab.bash("ls", nil)
			lab.edit("src/a.txt", "broken\n")
			lab.sh("git commit -qam broken")
			back()
			lab.sh("git merge -q f")
			if removed {
				lab.sh("git worktree remove --force .claude/worktrees/f && git branch -q -D f")
			}
			lab.expect(false)
			lab.bash(contentCheck, nil)
			if text, done := lab.doneText(); !done {
				t.Errorf("tested work is blocked: %s", text)
			}
		})
	}
}

// What passed in a worktree is tested, wherever it arrives.
func TestTestedWorkOfAWorktreeCountsWhereItIsMerged(t *testing.T) {
	for _, one := range []struct {
		name, before, merge string
		stop, tested        bool
	}{
		{"fast-forward", "", "git merge -q f", true, true},
		{"without a Stop there", "", "git merge -q f", false, true},
		{"worktree removed", "", "git merge -q f && git worktree remove --force .claude/worktrees/f && git branch -q -D f", true, true},
		{"worktree removed without a Stop there", "", "git merge -q f && git worktree remove --force .claude/worktrees/f && git branch -q -D f", false, true},
		{"without a Stop there, beside another file", "echo more >> notes.md && git commit -qam notes", "git merge -q -m merged f", false, true},
		{"without a Stop there, beside a file of the rule", "echo more >> src/b.txt && git commit -qnam other", "git merge -q -m merged f", false, false},
		{"without a Stop there, another content afterwards", "", "git merge -q f && echo other > src/a.txt && git commit -qnam other", false, false},
		{"a merge beside another file", "echo more >> notes.md && git commit -qam notes", "git merge -q -m merged f", true, true},
		{"a merge beside a file of the rule", "echo more >> src/b.txt && git commit -qnam other", "git merge -q -m merged f", true, false},
		{"another content afterwards", "", "git merge -q f && echo other > src/a.txt && git commit -qnam other", true, false},
	} {
		t.Run(one.name, func(t *testing.T) {
			lab := newContentLab(t)
			lab.newSession("one")
			back := lab.worktree()
			lab.bash("ls", nil)
			lab.edit("src/a.txt", "tested\n")
			lab.bash(contentCheck, nil)
			lab.sh("git commit -qnam tested")
			if one.stop {
				lab.expect(true)
			}
			back()
			if one.before != "" {
				lab.sh(one.before)
			}
			lab.sh(one.merge)
			lab.expect(one.tested)
		})
	}
}

// A pull that rebases tested work asks for a new run only if it brings a file of the rule
// before a passing Stop judged the work.
func TestTestedWorkSurvivesAPullWithRebase(t *testing.T) {
	for _, remote := range []string{"notes.md", "src/b.txt"} {
		for _, cleared := range []bool{false, true} {
			for _, stop := range []bool{false, true} {
				t.Run(fmt.Sprint(remote, ", cleared ", cleared, ", stop ", stop), func(t *testing.T) {
					lab := newContentLab(t)
					lab.newSession("one", "git checkout -q -B other base && echo theirs > "+remote+" && git commit -qam theirs && git checkout -q work")
					// The commit is older than the Stop after it, so its date is the real one.
					t.Setenv("GIT_COMMITTER_DATE", "")
					lab.edit("src/a.txt", "tested\n")
					lab.bash(contentCheck, nil)
					lab.bash("git commit -qam tested", nil)
					if stop {
						lab.expect(true)
					}
					if cleared {
						if _, stderr, code := lab.hook("claude-session-end", "SessionEnd", map[string]any{"reason": "clear"}); code != 0 {
							t.Fatalf("session end: %d %s", code, stderr)
						}
						lab.startAs("two", "clear")
					}
					lab.bash("git pull -q --rebase . other", nil)
					lab.expect(remote == "notes.md" || stop)
				})
			}
		}
	}
}

// The agent learns which form of a run counts before it writes the first one, and that
// form counts.
func TestASessionStartNamesTheRunThatCounts(t *testing.T) {
	rule := func(id, mode, command string) string {
		return "  - id: " + id + "\n    kind: require_command_success\n    mode: " + mode + "\n    when_paths: [\"src/**\"]\n    commands: [\"" + command + "\"]\n    message: run it\n"
	}
	const form = "set -o pipefail; sh check.sh 2>&1 | tail -20"
	for _, test := range []struct {
		name, rules string
		noted       bool
	}{
		{"blocking", rule("one", "block", contentCheck) + rule("two", "block", "make lint"), true},
		{"only a warning", rule("one", "warn", contentCheck), false},
		{"a pipe of its own", rule("one", "block", "sh check.sh | cat"), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			lab := newContentLabWithPolicy(t, "rules:\n"+test.rules)
			want := "Reconc reads the exit status of `sh check.sh`. A plain pipe hides it. To shorten the output write `" + form + "`."
			for _, hook := range []struct {
				route, source string
			}{
				{"claude-session-start", "startup"}, {"claude-session-start", "clear"}, {"claude-compaction-recovery", "compact"},
				{"codex-session-start", "startup"}, {"codex-compaction-recovery", "compact"},
			} {
				lab.session = "note-" + strings.Split(hook.route, "-")[0]
				stdout, stderr, code := lab.hook(hook.route, "SessionStart", map[string]any{"source": hook.source})
				if code != 0 || stderr != "" {
					t.Fatalf("%s: %d %s", hook.route, code, stderr)
				}
				var output struct {
					Hook struct {
						Event   string `json:"hookEventName"`
						Context string `json:"additionalContext"`
					} `json:"hookSpecificOutput"`
				}
				if stdout != "" {
					if err := json.Unmarshal([]byte(stdout), &output); err != nil {
						t.Fatal(err)
					}
				}
				count := strings.Count(output.Hook.Context, "Reconc reads the exit status")
				if test.noted && (count != 1 || !strings.Contains(output.Hook.Context, want) || output.Hook.Event != "SessionStart") || !test.noted && count != 0 {
					t.Errorf("%s with %s: %s", hook.route, hook.source, stdout)
				}
			}
		})
	}
	lab := newContentLab(t)
	lab.edit("src/a.txt", "edited\n")
	lab.hostRun(hostCall{command: "sh check.sh 2>&1 | tail -20"})
	lab.expect(false)
	lab.expectAdvice(form)
	lab.hostRun(hostCall{command: form})
	lab.expect(true)
	lab.hostRun(hostCall{command: "set -o pipefail; sh check.sh | grep FAIL", failed: true})
	lab.expect(true)
}

// otherSpelling names a directory without symbolic links, through one, or with the
// other letter case where the file system finds it so.
func otherSpelling(t *testing.T, directory, spelling string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(directory)
	if err != nil {
		t.Fatal(err)
	}
	switch spelling {
	case "link":
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(filepath.Dir(resolved), link); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(link, filepath.Base(resolved))
	case "letter case":
		parent := filepath.Dir(resolved)
		other := filepath.Join(filepath.Dir(parent), strings.ToUpper(filepath.Base(parent)), filepath.Base(resolved))
		if _, err := os.Stat(other); err != nil {
			t.Skip("this file system tells letter cases apart")
		}
		return other
	}
	return resolved
}

// Closing the agent or clearing the conversation proves nothing.
func TestEndedSessionsLeaveTheirCommitsOpen(t *testing.T) {
	lab := newContentLab(t)
	lab.newSession("closed")
	lab.edit("src/a.txt", "broken\n")
	lab.sh("git commit -qam broken")
	lab.expect(false)
	lab.end("other")
	if text, done := lab.doneText(); done {
		t.Errorf("done passes after the agent was closed: %s", text)
	}
	lab.exec()
	if text, done := lab.doneText(); !done {
		t.Errorf("done blocks tested work of the closed agent: %s", text)
	}
	for _, ended := range []bool{false, true} {
		lab.newSession(fmt.Sprint("cleared-", ended))
		lab.edit("src/a.txt", fmt.Sprintln("broken", ended))
		lab.sh("git commit -qam broken")
		if ended {
			lab.end("clear")
		}
		lab.startAs(fmt.Sprint("next-", ended), "clear")
		lab.expect(false)
		// Another content of the same file is as untested as the first one.
		lab.sh(fmt.Sprintf("echo other %t > src/a.txt && git commit -qam other", ended))
		lab.expect(false)
		lab.bash(contentCheck, nil)
		lab.expect(true)
	}
}

// Another session answers only for what it left behind.
func TestAnEndedSessionDoesNotCoverLaterChanges(t *testing.T) {
	lab := newContentLab(t)
	for _, changed := range []bool{false, true} {
		mine, other := fmt.Sprint("mine-", changed), fmt.Sprint("other-", changed)
		lab.startAs(mine, "startup")
		lab.session = other
		lab.edit("src/a.txt", other+"\n")
		lab.end("other")
		lab.session = mine
		if changed {
			time.Sleep(20 * time.Millisecond)
			lab.bash(breakA, nil)
		}
		if stop := lab.stopText(); strings.Contains(stop, `"block"`) != changed {
			t.Errorf("changed by this session %t: Stop says %q", changed, stop)
		}
	}
}

// A child agent of Codex has a session of its own and works for its parent.
func TestAParentAnswersForItsChild(t *testing.T) {
	lab := newContentLab(t)
	event := func(agent, event, name string, fields map[string]any) string {
		payload := map[string]any{"session_id": "parent", "hook_event_name": name, "cwd": lab.repo}
		if agent != "" {
			payload["agent_id"] = agent
		}
		for key, value := range fields {
			payload[key] = value
		}
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code := runWithStdin(t, string(body), "hook", "runtime", event, lab.repo)
		if code != 0 {
			t.Fatalf("%s: %d %s", event, code, stderr)
		}
		return stdout + stderr
	}
	event("", "codex-session-start", "SessionStart", map[string]any{"source": "startup"})
	event("child", "codex-subagent-start", "SubagentStart", map[string]any{"agent_type": "worker"})
	patch := map[string]any{
		"tool_name": "apply_patch", "tool_use_id": "1",
		"tool_input": map[string]any{"command": "*** Begin Patch\n*** Update File: src/a.txt\n@@\n-a\n+broken\n*** End Patch"},
	}
	event("child", "codex-pre-tool-use", "PreToolUse", patch)
	lab.write("src/a.txt", "broken\n")
	patch["tool_response"] = "Success"
	event("child", "codex-post-tool-use", "PostToolUse", patch)
	event("child", "codex-subagent-stop", "SubagentStop", map[string]any{"agent_type": "worker", "stop_hook_active": true})
	if stop := event("", "codex-stop", "Stop", map[string]any{"stop_hook_active": false}); !strings.Contains(stop, `"block"`) {
		t.Errorf("the parent finishes with the untested edit of its child: %q", stop)
	}
	lab.exec()
	if stop := event("", "codex-stop", "Stop", map[string]any{"stop_hook_active": false}); strings.Contains(stop, `"block"`) {
		t.Errorf("tested work of a child blocks its parent: %q", stop)
	}
}

// What a passing Stop judged stays judged after its receipts have expired.
func TestDoneKeepsWhatAStopJudged(t *testing.T) {
	lab := newContentLab(t)
	lab.edit("src/a.txt", "edited\n")
	lab.bash(contentCheck, nil)
	lab.expect(true)
	proofs, err := filepath.Glob(filepath.Join(os.Getenv(agentsession.StateRootEnv), "projects", "*", "worktree-proofs", "*"))
	if err != nil || len(proofs) == 0 {
		t.Fatalf("no receipts: %v, %v", proofs, err)
	}
	for _, proof := range proofs {
		if err := os.Remove(proof); err != nil {
			t.Fatal(err)
		}
	}
	lab.expect(true)
	lab.bash(breakA, nil)
	lab.expect(false)
}

// A Stop in the project also judges a worktree of the session. It says so, and what it
// advises works from where the agent is.
func TestAStopNamesTheWorktreeItIsAbout(t *testing.T) {
	lab := newContentLab(t)
	lab.newSession("one")
	back := lab.worktree()
	// The advice names the resolved path, also if TMPDIR leads over a link.
	worktree := otherSpelling(t, lab.repo, "resolved")
	lab.bash("ls", nil)
	lab.edit("src/a.txt", "edited\n")
	back()
	stop := lab.stopText()
	advice := fmt.Sprintf("reconc exec %s --shell -- 'sh check.sh'", worktree)
	if !strings.Contains(stop, `"block"`) || !strings.Contains(stop, "This concerns the checkout "+worktree) || !strings.Contains(stop, advice) {
		t.Fatalf("Stop does not name the worktree: %s", stop)
	}
	if stdout, stderr, code := runWithStdin(t, "", "exec", worktree, "--shell", "--", contentCheck); code != 0 {
		t.Fatalf("exec: %d %s %s", code, stdout, stderr)
	}
	if stop := lab.stopText(); strings.Contains(stop, `"block"`) {
		t.Errorf("following the advice does not help: %s", stop)
	}
}

// A worktree without a rule of the project cannot be judged. That holds a Stop once, and
// only for work that nothing proved.
func TestAPolicyGapHoldsAStopOnlyOnce(t *testing.T) {
	for _, proven := range []bool{false, true} {
		t.Run(fmt.Sprint("proven ", proven), func(t *testing.T) {
			lab := newContentLab(t)
			lab.newSession("one")
			back := lab.worktree()
			lab.bash("ls", nil)
			lab.edit("src/a.txt", "edited\n")
			if proven {
				lab.bash(contentCheck, nil)
				lab.expect(true)
			}
			back()
			lab.write("policies/more.yml", "rules:\n  - id: more\n    kind: forbid_command\n    commands: ['npm publish']\n    mode: block\n    message: m\n")
			if stdout, stderr, code := runWithStdin(t, "", "refresh", lab.repo); code != 0 {
				t.Fatalf("refresh: %d %s %s", code, stdout, stderr)
			}
			held := []bool{}
			for range 3 {
				_, stderr, code := lab.hook("claude-stop", "Stop", map[string]any{"stop_hook_active": len(held) > 0})
				held = append(held, code == 2)
				if code == 2 && !strings.Contains(stderr, "it drops the rules more") {
					t.Errorf("the gap is not named: %s", stderr)
				}
			}
			if want := []bool{!proven, false, false}; !slices.Equal(held, want) {
				t.Errorf("held = %v, want %v", held, want)
			}
		})
	}
}

// A host without a tool for reading shows files by commands. A person who commits has no
// session at all that could tell what was read.
func TestReadsAreKnownFromCommandsAndNotAskedOfAPerson(t *testing.T) {
	const rules = "rules:\n  - id: read-first\n    kind: require_read\n    mode: block\n    paths: ['src/**']\n    before_paths: ['notes.md']\n    message: read the notes\n"
	lab := newContentLabWithPolicy(t, rules)
	for _, step := range []struct {
		command string
		read    bool
	}{{"grep n notes.md", false}, {"cat notes.md > copy.txt", false}, {"sed -n '1,20p' notes.md", true}} {
		lab.bash(step.command, nil)
		_, _, code := lab.hook("claude-pre-tool-use", "PreToolUse", map[string]any{
			"tool_name": "Write", "tool_use_id": step.command, "tool_input": map[string]any{"file_path": filepath.Join(lab.repo, "src", "a.txt"), "content": "x"},
		})
		if admitted := code == 0; admitted != step.read {
			t.Errorf("after %q the edit is admitted = %t, want %t", step.command, admitted, step.read)
		}
	}

	person := newContentLabWithPolicy(t, rules)
	person.write("src/a.txt", "edited\n")
	person.sh("git add src/a.txt")
	if _, _, code := runWithStdin(t, "", "ci", person.repo, "--staged"); code != 2 {
		t.Errorf("a session that read nothing may commit: exit %d", code)
	}
	person.end("other")
	stdout, stderr, code := runWithStdin(t, "", "ci", person.repo, "--staged")
	if code != 0 || !strings.Contains(stdout, "Not checked, because no agent session tells what was read: read-first.") {
		t.Errorf("a person cannot commit: exit %d\n%s%s", code, stdout, stderr)
	}
}
