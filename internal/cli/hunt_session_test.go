//go:build !windows

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/runtime/agentsession"
)

func huntLab(t *testing.T) *contentLab {
	t.Helper()
	lab := newContentLabWithPolicy(t, strings.SplitN(twoSpellings, "  - id: generated", 2)[0])
	lab.write("check.sh", "grep -q good src/a.txt\n")
	lab.write("src/a.txt", "good\n")
	lab.sh("git add . && git commit -qm setup")
	lab.session = "s"
	lab.start()
	return lab
}

// The commit holds what was staged, not what was tested.
func TestPartlyStagedCommitIsNotProven(t *testing.T) {
	lab := huntLab(t)
	lab.edit("src/a.txt", "bad\n")
	lab.sh("git add src/a.txt")
	lab.edit("src/a.txt", "good again\n")
	lab.bash("sh check.sh", nil)
	lab.sh("git commit -qm partly --no-verify")
	lab.expectStop(false, "pass")
	lab.run(0, "done", lab.repo)
	lab.sh("git checkout -- src/a.txt")
	if out, _, code := runWithStdin(t, "", "done", lab.repo); code != 2 {
		t.Fatalf("the untested commit counts as done: %s", out)
	}
	if text := lab.stopText(); !strings.Contains(text, "check.sh") {
		t.Fatalf("Stop: %s", text)
	}
	// Taking back a change that began before the session is no work.
	clean := huntLab(t)
	clean.sh("printf 'mine\\n' > src/b.txt && git add . && git commit -qm b && printf 'other\\n' > src/b.txt")
	clean.startAs("later", "startup")
	clean.expectStop(false, "pass")
	clean.sh("git checkout -- src/b.txt")
	clean.run(0, "done", clean.repo)
}

func TestWrappedFailureEndsAnEarlierSuccess(t *testing.T) {
	for _, command := range []string{"time sh check.sh", "set -e; sh check.sh", "sh check.sh || exit 1", "CI=1 sh check.sh"} {
		lab := huntLab(t)
		lab.edit("src/a.txt", "good 2\n")
		lab.bash("sh check.sh", nil)
		lab.run(0, "done", lab.repo)
		lab.bashFails(command, "again")
		if _, _, code := runWithStdin(t, "", "done", lab.repo); code != 2 {
			t.Errorf("%s: the later failure is ignored", command)
		}
	}
}

func TestQuotedDirectoryChange(t *testing.T) {
	lab := huntLab(t)
	lab.edit("src/a.txt", "good 2\n")
	lab.bash(fmt.Sprintf("cd %q && sh check.sh", lab.repo), nil)
	lab.run(0, "done", lab.repo)
}

func TestDamagedPointerRepairsItself(t *testing.T) {
	lab := huntLab(t)
	matches, err := filepath.Glob(filepath.Join(os.Getenv("RECONC_CLAUDE_STATE_DIR"), "projects", "*", "active-session.txt"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("%v %v", matches, err)
	}
	if err := os.WriteFile(matches[0], nil, 0o600); err != nil {
		t.Fatal(err)
	}
	lab.edit("src/a.txt", "good 2\n")
	lab.bash("sh check.sh", nil)
	lab.expectStop(false, "pass")
	if id, err := agentsession.ResolveActiveSessionID(lab.repo); err != nil || id != "s" {
		t.Fatalf("%q %v", id, err)
	}
}

func TestUnwritableStateReleasesTheAgent(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes everywhere")
	}
	lab := huntLab(t)
	lab.edit("src/a.txt", "good 2\n")
	matches, _ := filepath.Glob(filepath.Join(os.Getenv("RECONC_CLAUDE_STATE_DIR"), "projects", "*"))
	var closed []string
	for _, root := range matches {
		_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				closed = append(closed, path)
			}
			return nil
		})
	}
	for _, path := range closed {
		if err := os.Chmod(path, 0o500); err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		for _, path := range closed {
			_ = os.Chmod(path, 0o700)
		}
	}()
	lab.hook("claude-stop", "Stop", nil)
	if out, diag, code := lab.hook("claude-stop", "Stop", map[string]any{"stop_hook_active": true}); code != 0 || strings.Contains(out, `"block"`) {
		t.Errorf("the repeated Stop still holds the agent: %d %s %s", code, out, diag)
	}
}

func TestHugePatchIsRefusedBefore(t *testing.T) {
	lab := huntLab(t)
	var patch strings.Builder
	patch.WriteString("*** Begin Patch\n")
	for n := range 2100 {
		fmt.Fprintf(&patch, "*** Add File: src/f%d\n+x\n", n)
	}
	patch.WriteString("*** End Patch")
	_, diag, code := lab.hook("codex-pre-tool-use", "PreToolUse", map[string]any{"tool_name": "apply_patch", "tool_input": map[string]any{"command": patch.String()}, "tool_use_id": "p"})
	if code != 2 || !strings.Contains(diag, "split it") {
		t.Fatalf("%d %s", code, diag)
	}
}

func TestCodexWorkdirRun(t *testing.T) {
	repo := bootstrapE2ERepo(t)
	if err := os.Mkdir(filepath.Join(repo, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := codexLog(t, codexRecord(filepath.Join(repo, "sub"), "run", "go test ./..."))
	body := fmt.Sprintf(`{"session_id":"w","turn_id":"turn","cwd":%q,"transcript_path":%q,"tool_name":"Bash","tool_input":{"command":"go test ./...","workdir":"sub"},"tool_use_id":"run","tool_response":"ok"}`, repo, path)
	if _, diag, _ := runWithStdin(t, body, "hook", "runtime", "codex-post-tool-use", repo); strings.Contains(diag, "inconsistent") {
		t.Fatal(diag)
	}
}
