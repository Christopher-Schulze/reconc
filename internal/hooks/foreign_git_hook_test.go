package hooks

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Git tracks no hook, so the copy that --force keeps is the only one.
func TestForceKeepsTheFormerGitHook(t *testing.T) {
	repo := t.TempDir()
	if output, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	const own = "#!/bin/sh\nmake lint\n"
	hook := filepath.Join(repo, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hook, []byte(own), 0o755); err != nil {
		t.Fatal(err)
	}
	status, err := InspectPlatform(repo, KindGitPreCommit)
	if err != nil || status.State != StateAbsent || status.Installed || !strings.Contains(status.Detail, "another tool") || status.Advice() != "" {
		t.Fatalf("status of a foreign hook: %+v, %v", status, err)
	}
	if _, err := Install(KindGitPreCommit, repo, false); err == nil || !strings.Contains(err.Error(), "foreign hook") {
		t.Fatalf("install without force: %v", err)
	}
	report, err := Install(KindGitPreCommit, repo, true)
	if err != nil || !strings.Contains(report.NextAction, "pre-commit.before-reconc") {
		t.Fatalf("install with force: %+v, %v", report, err)
	}
	if again, err := Install(KindGitPreCommit, repo, true); err != nil || again.Action != "unchanged" {
		t.Fatalf("second install: %+v, %v", again, err)
	}
	removed, err := Uninstall(KindGitPreCommit, repo)
	if err != nil || removed.Action != "removed" || !strings.Contains(removed.NextAction, "active again") {
		t.Fatalf("uninstall: %+v, %v", removed, err)
	}
	body, err := os.ReadFile(hook)
	info, statErr := os.Stat(hook)
	if err != nil || statErr != nil || string(body) != own || info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("former hook: %q, %v, %v", body, err, statErr)
	}

	// The copy of an earlier replacement is never lost to a later one.
	if err := os.WriteFile(hook+formerHookSuffix, []byte("older\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(KindGitPreCommit, repo, true); err == nil || !strings.Contains(err.Error(), "keeps an earlier hook") {
		t.Fatalf("install over an earlier copy: %v", err)
	}
	if body, err := os.ReadFile(hook); err != nil || string(body) != own {
		t.Fatalf("hook after a refused install: %q, %v", body, err)
	}
}

func TestStatusSeesReconcInTheHookOfAnotherTool(t *testing.T) {
	repo := t.TempDir()
	if output, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	for path, body := range map[string]string{".git/hooks/pre-commit": "#!/bin/sh\nexec lefthook run pre-commit\n", "lefthook.yml": "pre-commit:\n  commands:\n    policy:\n      run: reconc ci . --staged\n"} {
		if err := os.WriteFile(filepath.Join(repo, path), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	status, err := InspectPlatform(repo, KindGitPreCommit)
	if err != nil || status.State != StateAbsent || !strings.Contains(status.Detail, "calls `reconc ci` in lefthook.yml") {
		t.Fatalf("status: %+v, %v", status, err)
	}
}
