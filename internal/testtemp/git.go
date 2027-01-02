package testtemp

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/boundedio"
)

const (
	maxTestFile   = 64 << 20
	maxTestOutput = 1 << 20
)

var (
	gitLock sync.Mutex
	// gitDirectories are Git directories that later repositories start with, by what is in them.
	gitDirectories = map[string]string{}
)

// InitGit makes root a repository with an author and without commits. The first one is made by
// Git, and the others are copies of it, which saves several processes for each.
func InitGit(t testing.TB, root string) {
	t.Helper()
	gitLock.Lock()
	defer gitLock.Unlock()
	copyGit(t, root, "empty", func(template string) {
		gitCommands(t, template, []string{"init", "-q", "-b", "main"}, []string{"config", "user.name", "t"}, []string{"config", "user.email", "t@example.com"},
			[]string{"config", "commit.gpgsign", "false"}, []string{"config", "gc.auto", "0"}, []string{"config", "maintenance.auto", "false"})
		if err := os.RemoveAll(filepath.Join(template, ".git", "hooks")); err != nil {
			t.Fatal(err)
		}
	})
}

// CommitFirst makes root a repository whose first commit holds all of its files. Equal files
// give a copy of the repository that Git made for them before.
func CommitFirst(t testing.TB, root, message string) {
	t.Helper()
	InitGit(t, root)
	key := sha256.New()
	fmt.Fprintf(key, "%q\n", message)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if relative == ".git" {
			return fs.SkipDir
		}
		info, err := entry.Info()
		if err != nil || entry.IsDir() {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is no regular file", relative)
		}
		body, err := boundedio.ReadRegularFile(path, maxTestFile)
		fmt.Fprintf(key, "%q %o %x\n", relative, info.Mode().Perm(), sha256.Sum256(body))
		return err
	})
	commit := [][]string{{"add", "-A"}, {"commit", "-q", "--allow-empty", "-m", message}}
	if err != nil {
		gitCommands(t, root, commit...)
		return
	}
	gitLock.Lock()
	defer gitLock.Unlock()
	name := fmt.Sprintf("%x", key.Sum(nil))
	if _, made := gitDirectories[name]; made {
		if err := os.RemoveAll(filepath.Join(root, ".git")); err != nil {
			t.Fatal(err)
		}
		copyGit(t, root, name, nil)
		return
	}
	gitCommands(t, root, commit...)
	if packageRoot == "" {
		return
	}
	template := gitTemplate(t, name)
	if err := os.CopyFS(filepath.Join(template, ".git"), os.DirFS(filepath.Join(root, ".git"))); err != nil {
		t.Fatal(err)
	}
	gitDirectories[name] = template
}

func gitTemplate(t testing.TB, name string) string {
	t.Helper()
	// It outlives the test, which can have a TMPDIR of its own, and the root of the package takes
	// it away.
	template, err := os.MkdirTemp(packageRoot, "git-"+name[:5]+"-")
	if err != nil {
		t.Fatal(err)
	}
	return template
}

func copyGit(t testing.TB, root, name string, prepare func(template string)) {
	t.Helper()
	if packageRoot == "" {
		// Nothing takes a template away here.
		prepare(root)
		return
	}
	if gitDirectories[name] == "" {
		template := gitTemplate(t, name)
		prepare(template)
		gitDirectories[name] = template
	}
	if err := os.CopyFS(filepath.Join(root, ".git"), os.DirFS(filepath.Join(gitDirectories[name], ".git"))); err != nil {
		t.Fatal(err)
	}
}

func gitCommands(t testing.TB, root string, commands ...[]string) {
	t.Helper()
	for _, arguments := range commands {
		command := exec.Command("git", append([]string{"-c", "core.hooksPath=" + os.DevNull}, arguments...)...)
		command.Dir = root
		if output, err := boundedexec.CombinedOutput(command, maxTestOutput); err != nil {
			t.Fatalf("git %q: %v\n%s", arguments, err, output)
		}
	}
}
