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
