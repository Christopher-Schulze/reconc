package agentsession

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// commitComparisonLab builds commits whose files change in every way Git
// tells apart, and leaves the last changes uncommitted.
func commitComparisonLab(t *testing.T) (repo string, commits []string) {
	t.Helper()
	repo = t.TempDir()
	git := func(arguments ...string) string {
		t.Helper()
		output, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid",
			"-c", "commit.gpgsign=false", "-c", "protocol.file.allow=always"}, arguments...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", arguments, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	write := func(path, body string) {
		t.Helper()
		full := filepath.Join(repo, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(path string) {
		t.Helper()
		if err := os.Remove(filepath.Join(repo, filepath.FromSlash(path))); err != nil {
			t.Fatal(err)
		}
	}
	commit := func() {
		git("add", "-A")
		git("commit", "-q", "-m", "step")
		commits = append(commits, git("rev-parse", "HEAD"))
	}
	git("init", "-q")
	for _, path := range []string{"same", "edited", "back", "staged", "removed", "gone", "renamed", "mode", "a[1].txt", "a1.txt", "sub/in", "sub/ü b"} {
		write(path, path+"\n")
	}
	commit()
	write("edited", "2\n")
	write("back", "2\n")
	write("sub/in", "2\n")
	write("added", "added\n")
	remove("removed")
	commit()
	write("a1.txt", "3\n")
	git("mv", "renamed", "moved")
	commit()

	write("back", "back\n")
	write("a[1].txt", "dirty\n")
	write("sub/ü b", "dirty\n")
	write("staged", "staged\n")
	git("add", "staged")
	write("staged", "staged\nagain\n")
	remove("gone")
	git("rm", "-q", "--cached", "added")
	write("untracked", "new\n")
	write("intent", "new\n")
	git("add", "-N", "intent")
	if runtime.GOOS != "windows" {
		if err := os.Chmod(filepath.Join(repo, "mode"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return repo, commits
}

// The whole-worktree diff is the definition of the answer. The cheaper
// comparison has to agree with it for every path Git tracks.
func TestCommitComparisonMatchesTheWholeWorktreeDiff(t *testing.T) {
	repo, commits := commitComparisonLab(t)
	for _, root := range []string{repo, filepath.Join(repo, "sub")} {
		if compared := requireCommitComparison(t, root, commits); compared == 0 {
			t.Fatal("nothing differs in the lab")
		}
	}
}

func requireCommitComparison(t *testing.T, root string, commits []string) int {
	t.Helper()
	empty, err := comparableTree(root, "unborn")
	if err != nil {
		t.Fatal(err)
	}
	current, err := captureWorkState(root)
	if err != nil {
		t.Fatal(err)
	}
	differing := 0
	for _, head := range append([]string{"unborn"}, commits...) {
		base := head
		if head == "unborn" {
			base = empty
		}
		want, err := differingPaths(root, "diff", base, "--")
		if err != nil {
			t.Fatal(err)
		}
		got, err := pathsDifferingFromCommit(root, head, current)
		if err != nil {
			t.Fatal(err)
		}
		tracked := func(paths []string) []string {
			paths = slices.DeleteFunc(slices.Clone(paths), func(path string) bool {
				_, untracked := current.untracked[path]
				return untracked
			})
			slices.Sort(paths)
			return paths
		}
		if got, want := tracked(got), tracked(want); !slices.Equal(got, want) {
			t.Errorf("%s from %.8s:\n got %q\nwant %q", filepath.Base(root), head, got, want)
		}
		differing += len(want)
	}
	return differing
}

// Many changed paths do not fit on one command line; the answer stays the same.
func TestCommitComparisonWithManyChangedPaths(t *testing.T) {
	repo, commits := commitComparisonLab(t)
	directory := strings.Repeat("long-name-", 15)
	if err := os.Mkdir(filepath.Join(repo, directory), 0o755); err != nil {
		t.Fatal(err)
	}
	for index := range 200 {
		if err := os.WriteFile(filepath.Join(repo, directory, strconv.Itoa(index)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGitGuardTestCommand(t, "-C", repo, "add", directory)
	current, err := captureWorkState(repo)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pathsDifferingFromCommit(repo, commits[0], current)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, directory+"/199") || !slices.Contains(got, "edited") || slices.Contains(got, "back") {
		t.Fatalf("differing paths: %q", got)
	}
}

func TestEachCommitIsComparedOncePerObservation(t *testing.T) {
	repo, commits := commitComparisonLab(t)
	recorded := []observedWorkState{}
	for _, head := range commits[:2] {
		state := observedWorkState{}
		state.state.Head = head
		recorded = append(recorded, state)
	}
	current, err := captureWorkState(repo)
	if err != nil {
		t.Fatal(err)
	}
	calls := countGitCalls(t, "diff", "diff-tree")
	var first []string
	for range 5 {
		for index, before := range recorded {
			changed, err := changedSince(repo, before.state, current)
			if err != nil {
				t.Fatal(err)
			}
			if index == 0 && first == nil {
				first = changed
			} else if index == 0 && !slices.Equal(first, changed) {
				t.Fatalf("the repeated answer differs: %q and %q", first, changed)
			}
		}
	}
	// Only the first commit shares a changed path with HEAD, whose file decides.
	if calls() != 3 {
		t.Fatalf("%d comparisons for two commits, want one each and one of files", calls())
	}

	// A later observation must see what changed since the first one.
	if err := os.WriteFile(filepath.Join(repo, "same"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	later, err := captureWorkState(repo)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := changedSince(repo, recorded[0].state, later)
	if err != nil || !slices.Contains(changed, "same") || slices.Contains(first, "same") {
		t.Fatalf("later observation: %q, %v", changed, err)
	}

	// A commit that is gone stays a failure on every question.
	missing := observedWorkState{}
	missing.state.Head = strings.Repeat("1", 40)
	for range 2 {
		if _, err := changedSince(repo, missing.state, later); err == nil {
			t.Fatal("a missing commit was compared")
		}
	}
}
