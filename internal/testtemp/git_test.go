package testtemp

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ownRoot gives one test what UseShortRoot gives a package.
func ownRoot(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_TEMPLATE_DIR", "")
	root, made := packageRoot, gitDirectories
	packageRoot, gitDirectories = t.TempDir(), map[string]string{}
	t.Cleanup(func() { packageRoot, gitDirectories = root, made })
	if err := useSmallRepositories(packageRoot); err != nil {
		t.Fatal(err)
	}
}

func TestACopiedRepositoryIsLikeAMadeOne(t *testing.T) {
	ownRoot(t)
	git := func(root string, arguments ...string) string {
		t.Helper()
		command := exec.Command("git", arguments...)
		command.Dir = root
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("git %q: %v\n%s", arguments, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	make := func(body string, mode os.FileMode) string {
		t.Helper()
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "a.sh"), []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		CommitFirst(t, root, "base")
		if status := git(root, "status", "--porcelain"); status != "" {
			t.Errorf("the repository has changes: %s", status)
		}
		return git(root, "rev-parse", "HEAD") + " " + git(root, "ls-files", "-s")
	}
	first := make("one\n", 0o644)
	// A commit made again would have the time of now.
	t.Setenv("GIT_COMMITTER_DATE", "2001-01-01T00:00:00Z")
	if again := make("one\n", 0o644); again != first {
		t.Errorf("equal files gave %s and %s", first, again)
	}
	if other := make("two\n", 0o644); other == first || git(t.TempDir(), "version") == "" {
		t.Errorf("another file gave %s", other)
	}
	if executable := make("one\n", 0o755); !strings.Contains(executable, "100755") {
		t.Errorf("another mode gave %s", executable)
	}
}

// A commit in a repository of a test starts no upkeep, however the repository was made.
func TestARepositoryHasNoUpkeep(t *testing.T) {
	ownRoot(t)
	made, cloned, shared := t.TempDir(), filepath.Join(t.TempDir(), "clone"), t.TempDir()
	git := func(directory string, arguments ...string) string {
		t.Helper()
		command := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, arguments...)...)
		command.Dir, command.Env = directory, append(os.Environ(), "GIT_TRACE=1")
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("git %q: %v\n%s", arguments, err, output)
		}
		return string(output)
	}
	git(made, "init", "-q")
	git(made, "commit", "-q", "--allow-empty", "-m", "first")
	git(made, "clone", "-q", made, cloned)
	InitGit(t, shared)
	for _, root := range []string{made, cloned, shared} {
		if trace := git(root, "commit", "-q", "--allow-empty", "-m", "next"); strings.Contains(trace, "maintenance") {
			t.Errorf("%s: %s", root, trace)
		}
	}
	samples, err := filepath.Glob(filepath.Join(made, ".git", "hooks", "*"))
	if err != nil || len(samples) != 0 {
		t.Errorf("hooks %v: %v", samples, err)
	}
}
