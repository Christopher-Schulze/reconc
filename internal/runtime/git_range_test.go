package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A CI system usually clones only the newest commit. The answer has to say that.
func TestRangeProblemsNameWhatIsMissing(t *testing.T) {
	run := func(directory string, args ...string) {
		t.Helper()
		command := exec.Command("git", append([]string{"-c", "user.name=a", "-c", "user.email=a@example.invalid", "-c", "protocol.file.allow=always"}, args...)...)
		command.Dir = directory
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
	origin := t.TempDir()
	run(origin, "init", "-q", "-b", "main")
	run(origin, "commit", "-q", "--allow-empty", "-m", "one")
	run(origin, "checkout", "-q", "-b", "work")
	for _, text := range []string{"1", "2"} {
		if err := os.WriteFile(filepath.Join(origin, "a"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		run(origin, "add", "a")
		run(origin, "commit", "-q", "-m", text)
	}
	clones := t.TempDir()
	run(clones, "clone", "-q", "--depth", "1", "--branch", "work", "file://"+origin, "shallow")
	run(clones, "clone", "-q", "--branch", "work", "file://"+origin, "whole")
	shallow, whole := filepath.Join(clones, "shallow"), filepath.Join(clones, "whole")
	run(whole, "checkout", "-q", "--orphan", "alone")
	run(whole, "commit", "-q", "--allow-empty", "-m", "alone")
	run(whole, "checkout", "-q", "work")
	expect := func(directory, base, want string) {
		t.Helper()
		if _, _, err := CollectGitWritePaths(directory, false, base, ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s from %s: %v, want %q", filepath.Base(directory), base, err, want)
		}
	}
	expect(shallow, "main", "is shallow and does not hold main; fetch the whole history first, in GitHub Actions with `fetch-depth: 0`")
	expect(shallow, "HEAD~1", "is shallow and does not hold HEAD~1")
	run(shallow, "fetch", "-q", "--depth", "1", "origin", "main:refs/remotes/origin/main")
	expect(shallow, "origin/main", "is shallow and does not hold the common ancestor of origin/main and HEAD")
	expect(whole, "main", "there is no revision main here, but origin/main; name that one")
	expect(whole, "nowhere", "there is no revision nowhere here")
	expect(whole, "alone", "have no common ancestor")
	if paths, _, err := CollectGitWritePaths(whole, false, "origin/main", ""); err != nil || len(paths) != 1 {
		t.Errorf("whole clone: %v %v", paths, err)
	}
}
