package bootstrap

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/hooks"
)

// writtenFiles lists what a setup leaves, without the digests that a time or a random name
// would change.
func writtenFiles(t *testing.T, repo string) string {
	t.Helper()
	var paths []string
	err := filepath.WalkDir(repo, func(path string, entry os.DirEntry, err error) error {
		relative, _ := filepath.Rel(repo, path)
		relative = filepath.ToSlash(relative)
		if err != nil || entry.IsDir() || strings.HasPrefix(relative, ".git/") && relative != hooks.GitPreCommitPath || strings.HasPrefix(relative, ".reconc/bootstrap-") && !strings.HasPrefix(relative, ".reconc/bootstrap-started") {
			return err
		}
		body := readTestFile(t, repo, relative)
		if relative == RepositoryReceiptRelativePath || relative == policyLockfilePath {
			body = ""
		}
		paths = append(paths, relative+"\n"+body)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(paths, "\n")
}

// A first setup can die before and after each of its steps. The next plain init finishes it
// with the same choices, and the result is the one of a setup that nobody stopped.
func TestAKilledFirstInitIsFinishedByTheNextOne(t *testing.T) {
	request := func(repo string) InitRequest {
		return InitRequest{
			RepoRoot: repo, Profile: ProfileMinimal, Tests: "go test ./cmd/...", HooksExplicit: true,
			Hooks: []string{hooks.KindClaudeCode, hooks.KindCodex, hooks.KindGitPreCommit},
		}
	}
	files := map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n", "AGENTS.md": "# mine\n"}
	whole := existingRepository(t, files)
	want := initWith(t, request(whole))
	wanted, receipt := writtenFiles(t, whole), loadReceiptOf(t, whole)
	previous := afterSetupStep
	t.Cleanup(func() { afterSetupStep = previous })
	for survived := 0; ; survived++ {
		repo := existingRepository(t, files)
		steps, died := 0, false
		afterSetupStep = func() {
			if steps++; steps > survived {
				panic("killed")
			}
		}
		func() {
			defer func() { died = recover() != nil }()
			_, _ = Initialize(request(repo), "test-version")
		}()
		afterSetupStep = previous
		if !died {
			if survived < 10 {
				t.Fatalf("the setup has only %d steps", survived)
			}
			return
		}
		report, err := Initialize(InitRequest{RepoRoot: repo}, "test-version")
		if err != nil || report.Status != InitComplete {
			t.Fatalf("after %d steps: %v %s", survived, err, report.NextAction)
		}
		got := loadReceiptOf(t, repo)
		if !slices.Equal(got.Hooks, want.Hooks) || !slices.EqualFunc(got.ManagedFiles, receipt.ManagedFiles, func(a, b ManagedFile) bool { return a == b }) ||
			!slices.Equal(got.UserOwnedPaths, receipt.UserOwnedPaths) || len(got.GeneratedArtifacts) != len(receipt.GeneratedArtifacts) {
			t.Errorf("after %d steps the receipt is another one:\n%+v\n%+v", survived, got, receipt)
		}
		if left := writtenFiles(t, repo); left != wanted {
			t.Errorf("after %d steps the files are others:\n%s", survived, left)
		}
	}
}

// What somebody wrote into a file of the interrupted setup is theirs.
func TestTakingBackAnInterruptedInitKeepsChangedFiles(t *testing.T) {
	repo := existingRepository(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n"})
	previous := afterSetupStep
	t.Cleanup(func() { afterSetupStep = previous })
	afterSetupStep = func() {
		if _, err := os.Lstat(filepath.Join(repo, ".reconc.yml")); err == nil {
			panic("killed")
		}
	}
	func() {
		defer func() { _ = recover() }()
		_, _ = Initialize(InitRequest{RepoRoot: repo}, "test-version")
	}()
	afterSetupStep = previous
	policy := readTestFile(t, repo, ".reconc.yml") + "# mine\n"
	writeBootstrapTestFile(t, repo, ".reconc.yml", policy, 0o644)
	report, err := Initialize(InitRequest{RepoRoot: repo}, "test-version")
	if err != nil || report.Status != InitComplete || report.ReceiptPath == nil {
		t.Fatalf("%v %+v", err, report)
	}
	if readTestFile(t, repo, ".reconc.yml") != policy {
		t.Error("the changed policy is gone")
	}
}

// Where every file is there already, the setup still records what it owns.
func TestInitRecordsASetupThatFindsEverything(t *testing.T) {
	repo := existingRepository(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n"})
	initWith(t, InitRequest{RepoRoot: repo})
	if err := os.Remove(filepath.Join(repo, filepath.FromSlash(RepositoryReceiptRelativePath))); err != nil {
		t.Fatal(err)
	}
	for _, record := range []string{"bootstrap-plan-*.json", "bootstrap-install-*.json"} {
		found, _ := filepath.Glob(filepath.Join(repo, ".reconc", record))
		for _, path := range found {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
	}
	report, err := Initialize(InitRequest{RepoRoot: repo, Profile: ProfileExisting}, "test-version")
	if err != nil || report.Status != InitComplete {
		t.Fatalf("%v %+v", err, report)
	}
	owned := loadReceiptOf(t, repo).ManagedFiles
	if !slices.ContainsFunc(owned, func(file ManagedFile) bool { return file.Path == hooks.WrapperPath }) {
		t.Errorf("the receipt does not own the wrapper: %+v", owned)
	}
	if removal, err := RemoveSetup(repo); err != nil || removal.Status != RemovalComplete {
		t.Fatalf("remove: %v %+v", err, removal)
	}
	if _, err := os.Lstat(filepath.Join(repo, "tools")); !os.IsNotExist(err) {
		t.Errorf("the wrapper is left behind: %v", err)
	}
}

// A Git hook that was installed on its own goes with the setup, because without a policy it
// refuses every commit.
func TestRemovalTakesASeparateGitHookAlong(t *testing.T) {
	const foreign = "#!/bin/sh\necho mine\n"
	for _, test := range []struct {
		name            string
		foreign, linked bool
		changed         bool
	}{{name: "installed later"}, {name: "over another hook", foreign: true}, {name: "from a linked worktree", linked: true}, {name: "changed", changed: true}} {
		t.Run(test.name, func(t *testing.T) {
			repo := existingRepository(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n"})
			hook := filepath.Join(repo, filepath.FromSlash(hooks.GitPreCommitPath))
			if test.foreign {
				writeBootstrapTestFile(t, repo, hooks.GitPreCommitPath, foreign, 0o755)
			}
			initWith(t, InitRequest{RepoRoot: repo, SkipGitHook: true})
			if _, err := hooks.Install(hooks.KindGitPreCommit, repo, true); err != nil {
				t.Fatal(err)
			}
			if test.changed {
				writeBootstrapTestFile(t, repo, hooks.GitPreCommitPath, readTestFile(t, repo, hooks.GitPreCommitPath)+"echo mine\n", 0o755)
			}
			at := repo
			if test.linked {
				testGit(t, repo, "add", "-A")
				testGit(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qnm", "setup")
				at = filepath.Join(t.TempDir(), "linked")
				testGit(t, repo, "worktree", "add", "-q", at)
			}
			removal, err := RemoveSetup(at)
			if err != nil || removal.Status != RemovalComplete {
				t.Fatalf("%v %+v", err, removal)
			}
			body, err := os.ReadFile(hook)
			switch {
			case test.changed:
				if err != nil || !strings.Contains(removal.NextAction, "`rm '"+hooks.GitPreCommitPath+"'`") || len(removal.Preserved) != 1 {
					t.Errorf("the changed hook: %v, %+v", err, removal)
				}
			case test.foreign:
				if string(body) != foreign {
					t.Errorf("the former hook is not back: %v %s", err, body)
				}
			case !os.IsNotExist(err):
				t.Errorf("the hook is left behind: %v", err)
			}
		})
	}
}
