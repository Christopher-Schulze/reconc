package bootstrap

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/compiler"
)

func testGitOutput(t *testing.T, repo string, args ...string) string {
	t.Helper()
	output, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return string(output)
}

func recordedRepository(t *testing.T, version string) string {
	t.Helper()
	repo := existingRepository(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n"})
	report, err := Initialize(InitRequest{RepoRoot: repo}, version)
	if err != nil || report.Status != InitComplete {
		t.Fatalf("init: %v %+v", err, report)
	}
	testGit(t, repo, "add", "-A")
	testGit(t, repo, "-c", "core.hooksPath=/dev/null", "commit", "-qm", "init")
	return repo
}

func completeInit(t *testing.T, repo, version string) *InitReport {
	t.Helper()
	report, err := Initialize(InitRequest{RepoRoot: repo}, version)
	if err != nil || report.Status != InitComplete {
		t.Fatalf("init: %v\n%+v", err, report)
	}
	verified, err := VerifyRepository(repo, version)
	if err != nil || !verified.Valid {
		t.Fatalf("verify: %v %+v", err, verified)
	}
	return report
}

func TestInitCompletesACloneWithoutChangingItsFiles(t *testing.T) {
	origin := recordedRepository(t, "test-version")
	clone := filepath.Join(t.TempDir(), "clone")
	testGit(t, origin, "clone", "-q", origin, clone)
	report := completeInit(t, clone, "test-version")
	if !report.Changed || !strings.Contains(strings.Join(report.Hooks, ","), "git-pre-commit") {
		t.Fatalf("report: %+v", report)
	}
	if _, err := os.Stat(filepath.Join(clone, ".git", "hooks", "pre-commit")); err != nil {
		t.Fatal(err)
	}
	if status := testGitOutput(t, clone, "status", "--porcelain"); status != "" {
		t.Fatalf("the clone differs from its origin:\n%s", status)
	}
	if again := completeInit(t, clone, "test-version"); again.Changed {
		t.Fatalf("a second init changed something: %+v", again)
	}
}

func TestInitWorksInALinkedWorktree(t *testing.T) {
	for name, recorded := range map[string]bool{"recorded setup": true, "first setup": false} {
		t.Run(name, func(t *testing.T) {
			var origin string
			if recorded {
				origin = recordedRepository(t, "test-version")
			} else {
				origin = existingRepository(t, nil)
				testGit(t, origin, "add", "-A")
				testGit(t, origin, "commit", "-qm", "base")
			}
			worktree := filepath.Join(t.TempDir(), "worktree")
			testGit(t, origin, "worktree", "add", "-q", worktree, "-b", "other")
			report := completeInit(t, worktree, "test-version")
			if notes := strings.Join(report.Notes, "\n"); strings.Contains(notes, "another tool") || !recorded && !strings.Contains(notes, "hook install git-pre-commit") {
				t.Fatalf("notes: %s", notes)
			}
		})
	}
}

func TestInitUpgradesWhatTheReceiptProves(t *testing.T) {
	repo := recordedRepository(t, "test-version")
	// Another build writes another compiler version into the lock.
	completeInit(t, repo, "next-version")
	receipt, err := LoadRepositoryReceipt(repo)
	if err != nil || receipt.ProductVersion != "next-version" {
		t.Fatalf("receipt: %v %+v", err, receipt)
	}
	writeBootstrapTestFile(t, repo, ".git/hooks/pre-commit", "#!/bin/sh\necho mine\n", 0o755)
	report, err := Initialize(InitRequest{RepoRoot: repo}, "last-version")
	if err != nil || report.Status != InitDrift || !strings.Contains(report.NextAction, "repo sync plan") {
		t.Fatalf("a changed hook: %v %+v", err, report)
	}
	if body := readTestFile(t, repo, ".git/hooks/pre-commit"); !strings.Contains(body, "echo mine") {
		t.Fatalf("init replaced the work of the user: %s", body)
	}
}

func TestARefreshedLockIsNoUserDrift(t *testing.T) {
	repo := recordedRepository(t, "test-version")
	policy := readTestFile(t, repo, ".reconc.yml")
	writeBootstrapTestFile(t, repo, ".reconc.yml", policy+"# a rule of the team\n", 0o644)
	if _, err := compiler.CompileRepoPolicy(repo, "test-version"); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"test-version", "next-version"} {
		plan, err := BuildSyncPlan(repo, version)
		if err != nil || len(plan.BlockingIssues) > 0 {
			t.Fatalf("%s: %v %v", version, err, plan.BlockingIssues)
		}
		if _, err := ApplySyncPlan(plan, plan.PlanDigest, version); err != nil {
			t.Fatalf("%s: %v", version, err)
		}
	}
	writeBootstrapTestFile(t, repo, ".reconc/policy.lock.json", "{\"mine\": true}\n", 0o644)
	if plan, err := BuildSyncPlan(repo, "test-version"); err != nil || len(plan.BlockingIssues) != 1 {
		t.Fatalf("a foreign lock: %v %+v", err, plan)
	}
}

func TestAnOlderBuildDoesNotTurnASetupBack(t *testing.T) {
	origin := recordedRepository(t, "9.2.0")
	clone := filepath.Join(t.TempDir(), "clone")
	testGit(t, origin, "clone", "-q", origin, clone)
	report, err := Initialize(InitRequest{RepoRoot: clone}, "9.1.0")
	if err == nil || report.Status != InitRefused || report.NextAction != "reconc update" || testGitOutput(t, clone, "status", "--porcelain") != "" {
		t.Fatalf("init: %v %+v", err, report)
	}
	completeInit(t, clone, "9.3.0")
}

// Git creates files with the umask of each developer. Linux distributions
// commonly use 002, careful users 077.
func TestInitCompletesACloneUnderAnotherUmask(t *testing.T) {
	origin := recordedRepository(t, "test-version")
	for name, removed := range map[string]os.FileMode{"group": 0o002, "private": 0o077} {
		t.Run(name, func(t *testing.T) {
			clone := filepath.Join(t.TempDir(), "clone")
			testGit(t, origin, "clone", "-q", origin, clone)
			for _, path := range strings.Fields(testGitOutput(t, clone, "ls-files")) {
				info, err := os.Stat(filepath.Join(clone, path))
				if err != nil {
					t.Fatal(err)
				}
				mode := 0o666 &^ removed
				if info.Mode().Perm()&0o100 != 0 {
					mode = 0o777 &^ removed
				}
				if err := os.Chmod(filepath.Join(clone, path), mode); err != nil {
					t.Fatal(err)
				}
			}
			completeInit(t, clone, "test-version")
			if completeInit(t, clone, "test-version").Changed {
				t.Fatal("a second init changed something")
			}
			completeInit(t, clone, "next-version")
			writeBootstrapTestFile(t, clone, "tools/reconc/bin/hook", "#!/bin/sh\n", 0o775)
			if report, err := Initialize(InitRequest{RepoRoot: clone}, "last-version"); err != nil || report.Status != InitDrift {
				t.Fatalf("a changed wrapper: %v %+v", err, report)
			}
		})
	}
}
