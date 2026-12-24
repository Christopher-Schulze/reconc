package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const pathOnlyPolicy = "rules:\n  - id: vendor\n    kind: deny_write\n    mode: block\n    paths: ['vendor/**']\n    message: vendored\n"

func writeCommitFile(t *testing.T, repo, relative, body string) {
	t.Helper()
	path := filepath.Join(repo, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func stagedCI(t *testing.T, repo string) (int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := Run([]string{"ci", repo, "--staged"}, "test", &stdout, &stderr)
	text := stdout.String() + stderr.String()
	if err != nil {
		text += err.Error()
	}
	return ExitCode(err), text
}

// The Git hook is shared by all branches. A branch from before the setup has no
// policy, but a commit that removes the policy is still judged.
func TestCIStagedLeavesBranchWithoutPolicyAlone(t *testing.T) {
	for _, entryDocument := range []string{"", "AGENTS.md"} {
		repo := t.TempDir()
		initGitRepo(t, repo)
		writeCommitFile(t, repo, "readme.txt", "x\n")
		if entryDocument != "" {
			writeCommitFile(t, repo, entryDocument, "# Agents\n")
		}
		gitCommand(t, repo, "add", ".")
		gitCommand(t, repo, "commit", "-qm", "before Reconc")
		writeCommitFile(t, repo, "a.txt", "a\n")
		gitCommand(t, repo, "add", ".")
		if exit, text := stagedCI(t, repo); exit != 0 || !strings.Contains(text, "no Reconc policy") {
			t.Fatalf("commit on a branch without policy: exit %d %s", exit, text)
		}
	}
	repo := makeCheckRepo(t, pathOnlyPolicy)
	initGitRepo(t, repo)
	gitCommand(t, repo, "add", ".")
	gitCommand(t, repo, "add", "-f", ".reconc/policy.lock.json")
	gitCommand(t, repo, "commit", "-qm", "initial")
	gitCommand(t, repo, "rm", "-q", "-r", "policies", ".reconc/policy.lock.json")
	if exit, text := stagedCI(t, repo); exit == 0 {
		t.Fatalf("a commit that deletes the policy passed: %s", text)
	}
}

const checkedPolicy = "rules:\n  - id: checked\n    kind: require_command_success\n    mode: block\n    when_paths: ['src/**']\n    commands: ['sh check.sh']\n    message: run the check\n"

func commitAll(t *testing.T, repo string) {
	t.Helper()
	gitCommand(t, repo, "add", "-A")
	gitCommand(t, repo, "commit", "-qm", "base")
}

func refreshPolicy(t *testing.T, repo string) {
	t.Helper()
	if text, code := runText("refresh", repo); code != 0 {
		t.Fatal(text)
	}
}

// Whoever weakens the policy without staging it would commit past the committed
// one, and the history would never show how.
func TestCIStagedRefusesAPolicyChangeThatTheCommitLacks(t *testing.T) {
	repo := makeCheckRepo(t, checkedPolicy)
	initGitRepo(t, repo)
	writeCommitFile(t, repo, ".gitignore", ".reconc/\n")
	writeCommitFile(t, repo, "src/a.txt", "a\n")
	commitAll(t, repo)
	writeCommitFile(t, repo, "src/a.txt", "broken\n")
	gitCommand(t, repo, "add", "src/a.txt")
	writeCommitFile(t, repo, "policies/rules.yml", strings.ReplaceAll(checkedPolicy, "src/**", "none/**"))
	refreshPolicy(t, repo)
	if exit, text := stagedCI(t, repo); exit != 2 || !strings.Contains(text, "policies/rules.yml changes the policy") {
		t.Fatalf("exit %d: %s", exit, text)
	}
}

func TestCIStagedJudgesACommitThatDeletesAnInlinePolicy(t *testing.T) {
	for _, document := range []string{"CLAUDE.md", "AGENTS.md"} {
		t.Setenv("RECONC_HOME", t.TempDir())
		repo := t.TempDir()
		initGitRepo(t, repo)
		writeCommitFile(t, repo, ".gitignore", ".reconc/\n")
		writeCommitFile(t, repo, document, "# x\n```reconc\n"+checkedPolicy+"```\n")
		refreshPolicy(t, repo)
		commitAll(t, repo)
		if err := os.RemoveAll(filepath.Join(repo, ".reconc")); err != nil {
			t.Fatal(err)
		}
		gitCommand(t, repo, "rm", "-q", document)
		writeCommitFile(t, repo, "src/a.txt", "broken\n")
		gitCommand(t, repo, "add", "-A")
		if exit, text := stagedCI(t, repo); exit == 0 {
			t.Fatalf("%s: a commit that deletes the policy passed: %s", document, text)
		}
	}
}

// Git keeps a name as the index has it, whatever the disk calls it now.
func TestCIStagedJudgesAFileThatTheIndexSpellsInOtherCase(t *testing.T) {
	repo := makeCheckRepo(t, checkedPolicy)
	initGitRepo(t, repo)
	writeCommitFile(t, repo, "src/a.txt", "a\n")
	if _, err := os.Lstat(filepath.Join(repo, "SRC")); err != nil {
		t.Skip("the file system tells letter case apart")
	}
	commitAll(t, repo)
	gitCommand(t, repo, "mv", "src", "other")
	gitCommand(t, repo, "mv", "other", "SRC")
	gitCommand(t, repo, "commit", "-qm", "upper case")
	for _, move := range [][2]string{{"SRC", "other"}, {"other", "src"}} {
		if err := os.Rename(filepath.Join(repo, move[0]), filepath.Join(repo, move[1])); err != nil {
			t.Fatal(err)
		}
	}
	writeCommitFile(t, repo, "src/a.txt", "broken\n")
	if text, code := runText("done", repo); code != 2 {
		t.Fatalf("done = %d: %s", code, text)
	}
	gitCommand(t, repo, "add", "-A")
	if exit, text := stagedCI(t, repo); exit != 2 {
		t.Fatalf("ci = %d: %s", exit, text)
	}
}
