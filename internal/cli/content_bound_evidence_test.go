package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/commandproof"
	"reconc.dev/reconc/internal/retention"
	"reconc.dev/reconc/internal/runtime/agentsession"
	"reconc.dev/reconc/internal/testtemp"
)

const contentCheck = "sh check.sh"

// A lab with its first session is the same for every test with the same policy. It is made
// once and copied after that, always to the same place, because what Reconc stores names it.
// The tests of this package run one after another. A test with two labs takes two places.
var (
	madeLabs   = map[string]string{}
	usedPlaces [8]bool
)

func labPlace(t *testing.T) string {
	t.Helper()
	for index, used := range usedPlaces {
		if used {
			continue
		}
		place := filepath.Join(os.TempDir(), fmt.Sprintf("lab-%d", index))
		usedPlaces[index] = true
		t.Cleanup(func() {
			if err := retention.RemoveTree(place); err != nil {
				t.Errorf("remove the lab: %v", err)
			}
			usedPlaces[index] = false
		})
		return place
	}
	t.Fatal("no place for another lab")
	return ""
}

// contentLab drives one real Git repository through the hook and CLI entry
// points a host uses.
type contentLab struct {
	t       *testing.T
	repo    string
	session string
	call    int
	// relative makes the host report edited paths relative to the repository.
	relative bool
}

func newContentLab(t *testing.T) *contentLab {
	t.Helper()
	return newContentLabWithPolicy(t, `rules:
  - id: checked
    kind: require_command_success
    mode: block
    when_paths: ["src/**"]
    commands: ["sh check.sh"]
    message: run the check
`)
}

func newContentLabWithPolicy(t *testing.T, rules string) *contentLab {
	t.Helper()
	if goruntime.GOOS == "windows" {
		t.Skip("drives POSIX shell commands")
	}
	place := labPlace(t)
	for name, directory := range map[string]string{"RECONC_HOME": "home", agentsession.StateRootEnv: "state"} {
		t.Setenv(name, filepath.Join(place, directory))
	}
	lab := &contentLab{t: t, repo: filepath.Join(place, "repo"), session: "one"}
	if made := madeLabs[place+rules]; made != "" {
		copyTree(t, made, place)
		return lab
	}
	for _, directory := range []string{lab.repo, os.Getenv("RECONC_HOME")} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fillCheckRepo(t, lab.repo, rules)
	lab.write(".gitignore", ".reconc/\n")
	lab.write("check.sh", "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(lab.repo, "check.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	lab.write("src/a.txt", "a\n")
	lab.write("src/b.txt", "b\n")
	lab.write("notes.md", "n\n")
	testtemp.CommitFirst(t, lab.repo, "base")
	lab.start()
	if !t.Failed() {
		made := filepath.Join(os.TempDir(), fmt.Sprintf("made-lab-%d", len(madeLabs)))
		copyTree(t, place, made)
		madeLabs[place+rules] = made
	}
	return lab
}

func (lab *contentLab) write(path, body string) {
	lab.t.Helper()
	full := filepath.Join(lab.repo, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		lab.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		lab.t.Fatal(err)
	}
}

func (lab *contentLab) sh(script string) {
	lab.t.Helper()
	command := exec.Command("sh", "-c", script)
	command.Dir = lab.repo
	if output, err := command.CombinedOutput(); err != nil {
		lab.t.Fatalf("%s: %v\n%s", script, err, output)
	}
}

func (lab *contentLab) hook(event, name string, fields map[string]any) (string, string, int) {
	lab.t.Helper()
	payload := map[string]any{"session_id": lab.session, "hook_event_name": name, "cwd": lab.repo}
	for key, value := range fields {
		payload[key] = value
	}
	body, err := json.Marshal(payload)
	if err != nil {
		lab.t.Fatal(err)
	}
	return runWithStdin(lab.t, string(body), "hook", "runtime", event, lab.repo)
}

func (lab *contentLab) start() {
	lab.t.Helper()
	if _, stderr, code := lab.hook("claude-session-start", "SessionStart", map[string]any{"source": "startup"}); code != 0 {
		lab.t.Fatalf("session start: %d %s", code, stderr)
	}
}

// edit is a write the host reports.
func (lab *contentLab) edit(path, body string) {
	lab.t.Helper()
	lab.write(path, body)
	lab.call++
	reported := filepath.Join(lab.repo, path)
	if lab.relative {
		reported = path
	}
	if _, stderr, code := lab.hook("claude-post-tool-use", "PostToolUse", map[string]any{
		"tool_name": "Write", "tool_use_id": fmt.Sprint("edit-", lab.call),
		"tool_input": map[string]any{"file_path": reported, "content": body}, "tool_response": map[string]any{},
	}); code != 0 {
		lab.t.Fatalf("edit: %d %s", code, stderr)
	}
}

// bash runs a command the way a host does: pre event, process, post event.
func (lab *contentLab) bash(command string, during func()) {
	lab.t.Helper()
	lab.call++
	fields := map[string]any{
		"tool_name": "Bash", "tool_use_id": fmt.Sprint("bash-", lab.call), "tool_input": map[string]any{"command": command},
	}
	if stdout, stderr, code := lab.hook("claude-pre-tool-use", "PreToolUse", fields); code != 0 {
		lab.t.Fatalf("pre %q: %d %s %s", command, code, stdout, stderr)
	}
	lab.sh(command)
	if during != nil {
		during()
	}
	fields["tool_response"] = map[string]any{"stdout": "", "stderr": "", "interrupted": false}
	if _, stderr, code := lab.hook("claude-post-tool-use", "PostToolUse", fields); code != 0 {
		lab.t.Fatalf("post %q: %d %s", command, code, stderr)
	}
}

func (lab *contentLab) exec() {
	lab.t.Helper()
	if stdout, stderr, code := runWithStdin(lab.t, "", "exec", lab.repo, "--shell", "--", contentCheck); code != 0 {
		lab.t.Fatalf("exec: %d %s %s", code, stdout, stderr)
	}
}

func (lab *contentLab) stopText() string {
	lab.t.Helper()
	stdout, stderr, _ := lab.hook("claude-stop", "Stop", map[string]any{"stop_hook_active": false})
	return stdout + stderr
}

func (lab *contentLab) doneText() (string, bool) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"done", lab.repo}, "test", &stdout, &stderr)
	return stdout.String() + stderr.String(), err == nil
}

func (lab *contentLab) expect(valid bool) {
	lab.t.Helper()
	stop := lab.stopText()
	if blocked := strings.Contains(stop, `"block"`); blocked == valid {
		lab.t.Errorf("Stop blocked=%t, want evidence valid=%t:\n%s", blocked, valid, stop)
	}
	if text, done := lab.doneText(); done != valid {
		lab.t.Errorf("done=%t, want %t:\n%s", done, valid, text)
	}
}

func TestContentChangeInvalidatesCommandSuccess(t *testing.T) {
	for _, test := range []struct{ name, change string }{
		{"in-place shell edit", "printf broken > src/a.txt"},
		{"one appended byte", "printf x >> src/a.txt"},
		{"interpreter", `perl -e 'open(F,">","src/a.txt"); print F "broken"'`},
		{"checkout", "git checkout -q -- src/a.txt && printf z > src/b.txt"},
		{"stash", "git stash -q && printf z > src/a.txt && git stash drop -q"},
		{"executable bit", "chmod +x src/a.txt"},
		{"untracked file", "printf new > src/new.txt"},
		{"deletion", "rm src/b.txt"},
		{"rename", "git mv src/b.txt src/c.txt"},
		{"file replaced by symlink", "rm src/b.txt && ln -s a.txt src/b.txt"},
		{"committed change", "printf broken > src/b.txt && git add src/b.txt && git commit -qm other"},
	} {
		t.Run(test.name, func(t *testing.T) {
			lab := newContentLab(t)
			lab.edit("src/a.txt", "edited\n")
			lab.bash(contentCheck, nil)
			lab.expect(true)
			if strings.Contains(test.name, "shell edit") {
				lab.bash(test.change, nil)
			} else {
				lab.sh(test.change)
			}
			if test.name == "checkout" || test.name == "stash" {
				// The session's own path returned to HEAD or changed again; only
				// the repository-wide gate still has a changed path to judge.
				if text, done := lab.doneText(); done {
					t.Fatalf("done accepted changed content:\n%s", text)
				}
				return
			}
			lab.expect(false)
			lab.bash(contentCheck, nil)
			lab.expect(true)
		})
	}
}

func TestSymlinkTargetInvalidatesCommandSuccess(t *testing.T) {
	lab := newContentLab(t)
	lab.sh("ln -s a.txt src/link")
	lab.edit("src/a.txt", "edited\n")
	lab.bash(contentCheck, nil)
	lab.expect(true)
	lab.sh("ln -sfn b.txt src/link")
	lab.expect(false)
}

func TestUnchangedContentKeepsCommandSuccess(t *testing.T) {
	for _, test := range []struct{ name, change string }{
		{"unrelated path", "printf more >> notes.md"},
		{"touch", "touch src/a.txt src/b.txt"},
		{"exact revert", "cp src/a.txt ../keep.$$ && printf x > src/a.txt && mv ../keep.$$ src/a.txt"},
		{"staging", "git add -A"},
	} {
		t.Run(test.name, func(t *testing.T) {
			lab := newContentLab(t)
			lab.edit("src/a.txt", "edited\n")
			lab.bash(contentCheck, nil)
			lab.sh(test.change)
			lab.expect(true)
		})
	}
	t.Run("commit of the tested content, then unrelated work", func(t *testing.T) {
		lab := newContentLab(t)
		lab.edit("src/a.txt", "edited\n")
		lab.edit("src/b.txt", "edited\n")
		lab.bash(contentCheck, nil)
		lab.sh("git add src/a.txt && git commit -qm part")
		lab.expect(true)
	})
	t.Run("filters and line endings", func(t *testing.T) {
		lab := newContentLab(t)
		lab.sh(`printf 'src/*.txt text eol=crlf\n' > .gitattributes && git add -A && git commit -qm attrs && rm src/b.txt && git checkout -q -- src/b.txt`)
		lab.edit("src/a.txt", "edited\r\n")
		lab.bash(contentCheck, nil)
		lab.sh("touch src/b.txt && git add src/a.txt && git commit -qm crlf")
		lab.edit("src/b.txt", "b\r\nmore\r\n")
		lab.expect(false)
		lab.bash(contentCheck, nil)
		lab.expect(true)
	})
}

func TestExecProvesWorkOutsideTheSession(t *testing.T) {
	for _, test := range []struct{ name, change string }{
		{"earlier edit", "printf earlier > src/a.txt"},
		{"rename", "git mv src/b.txt src/c.txt"},
		{"generator", "for i in 1 2 3; do echo $i > src/gen$i.txt; done"},
	} {
		t.Run(test.name, func(t *testing.T) {
			lab := newContentLab(t)
			lab.sh(test.change)
			if text, done := lab.doneText(); done {
				t.Fatalf("done accepted untested work:\n%s", text)
			}
			lab.exec()
			if text, done := lab.doneText(); !done {
				t.Fatalf("done refused proven work:\n%s", text)
			}
			if _, stderr, code := lab.hook("claude-session-end", "SessionEnd", map[string]any{"reason": "exit"}); code != 0 {
				t.Fatalf("session end: %d %s", code, stderr)
			}
			if text, done := lab.doneText(); !done {
				t.Fatalf("proof did not outlive its session:\n%s", text)
			}
			lab.sh("printf later > src/a.txt")
			if text, done := lab.doneText(); done {
				t.Fatalf("done accepted a later change:\n%s", text)
			}
			lab.exec()
			if text, done := lab.doneText(); !done {
				t.Fatalf("exec without a session proved nothing:\n%s", text)
			}
			lab.session = "two"
			lab.start()
			if text, done := lab.doneText(); !done {
				t.Fatalf("new session lost the proof:\n%s", text)
			}
		})
	}
}

func TestStagedExecProofFollowsContentIntoStop(t *testing.T) {
	lab := newContentLab(t)
	lab.edit("src/a.txt", "edited\n")
	lab.sh("git add -A")
	if stdout, stderr, code := runWithStdin(t, "", "exec", lab.repo, "--staged", "--shell", "--", contentCheck); code != 0 {
		t.Fatalf("staged exec: %d %s %s", code, stdout, stderr)
	}
	lab.expect(true)
	lab.sh("printf broken > src/a.txt")
	lab.expect(false)
}

func TestEditDuringTheRunIsNotAProof(t *testing.T) {
	lab := newContentLab(t)
	lab.edit("src/a.txt", "edited\n")
	lab.bash(contentCheck, func() { lab.edit("src/b.txt", "during\n") })
	lab.expect(false)
	text, _ := lab.doneText()
	if stop := lab.stopText(); !strings.Contains(stop+text, "src/b.txt changed while it ran") {
		t.Fatalf("advice does not name the changed path:\n%s\n%s", stop, text)
	}
	lab.bash(contentCheck, nil)
	lab.expect(true)
}

func TestTamperedWorktreeProofIsIgnored(t *testing.T) {
	lab := newContentLab(t)
	lab.sh("printf earlier > src/a.txt")
	lab.exec()
	root, err := agentsession.ResolveRepoRootRef(lab.repo)
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(commandproof.WorktreeProofDir(root.Path()), "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("receipts: %v %v", files, err)
	}
	body, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files[0], bytes.Replace(body, []byte(contentCheck), []byte("sh chekk.sh"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if text, done := lab.doneText(); done {
		t.Fatalf("tampered receipt was accepted:\n%s", text)
	}
}

func TestOnlyExpectedCommandsObserveContent(t *testing.T) {
	lab := newContentLab(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "git.log")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho \"$@\" >> '"+log+"'\nexec '"+realGit+"' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	count := func(command string) int {
		_ = os.Remove(log)
		lab.bash(command, nil)
		body, err := os.ReadFile(log)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return strings.Count(string(body), " status ")
	}
	if spawned := count("echo hello"); spawned != 0 {
		t.Fatalf("an unrelated command observed content %d times", spawned)
	}
	if spawned := count(contentCheck); spawned != 2 {
		t.Fatalf("an expected command observed content %d times, want start and end", spawned)
	}
}

func TestContentBindingCoversEveryCommandRuleKind(t *testing.T) {
	for _, test := range []struct{ name, rules string }{
		{"composite", `rules:
  - id: checked
    kind: all_of
    mode: block
    when_paths: ["src/{file}.txt"]
    message: run the check
    checks:
      - kind: require_command_success
        commands: ["sh check.sh"]
`},
		{"assurance", `rules:
  - id: checked
    kind: require_assurance
    mode: block
    when_paths: ["src/**"]
    message: run the check
    assurance:
      - id: live
        type: live_verification
        commands: ["sh check.sh"]
`},
	} {
		t.Run(test.name, func(t *testing.T) {
			lab := newContentLabWithPolicy(t, test.rules)
			lab.edit("src/a.txt", "edited\n")
			lab.bash(contentCheck, nil)
			lab.expect(true)
			lab.sh("printf broken > src/a.txt")
			lab.expect(false)
			lab.exec()
			lab.expect(true)
		})
	}
}

func TestForbiddenReceiptFromAnotherSessionDoesNotBlock(t *testing.T) {
	lab := newContentLabWithPolicy(t, `rules:
  - id: forbidden
    kind: forbid_command
    mode: block
    when_paths: ["src/**"]
    commands: ["sh check.sh"]
    message: never
`)
	if _, stderr, code := lab.hook("claude-session-end", "SessionEnd", map[string]any{"reason": "exit"}); code != 0 {
		t.Fatalf("session end: %d %s", code, stderr)
	}
	lab.sh("printf work > src/a.txt")
	lab.exec()
	lab.session = "two"
	lab.start()
	if text, done := lab.doneText(); !done {
		t.Fatalf("a command of another session violated this one:\n%s", text)
	}
}

// keptLab is a lab at one moment: its repository and everything that Reconc stored for it.
type keptLab struct {
	lab   contentLab
	kept  string
	parts []string
}

func (lab *contentLab) keep() *keptLab {
	lab.t.Helper()
	kept := &keptLab{lab: *lab, kept: testtemp.Dir(lab.t), parts: []string{lab.repo, os.Getenv(agentsession.StateRootEnv), os.Getenv("RECONC_HOME")}}
	for index, part := range kept.parts {
		copyTree(lab.t, part, filepath.Join(kept.kept, strconv.Itoa(index)))
	}
	return kept
}

// again brings the moment back in the same places.
func (kept *keptLab) again(t *testing.T) *contentLab {
	t.Helper()
	for index, part := range kept.parts {
		if err := retention.RemoveTree(part); err != nil {
			t.Fatal(err)
		}
		copyTree(t, filepath.Join(kept.kept, strconv.Itoa(index)), part)
	}
	lab := kept.lab
	lab.t = t
	return &lab
}

// copyTree keeps modes and times, which private state and Git look at.
func copyTree(t *testing.T, from, to string) {
	t.Helper()
	if _, err := os.Stat(from); os.IsNotExist(err) {
		return
	}
	if output, err := exec.Command("cp", "-Rp", from, to).CombinedOutput(); err != nil {
		t.Fatalf("copy %s: %v\n%s", from, err, output)
	}
}
