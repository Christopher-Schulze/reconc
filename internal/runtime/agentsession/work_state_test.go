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
	"time"

	"reconc.dev/reconc/internal/commandreceipt"
	"reconc.dev/reconc/internal/workstate"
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
		between, err := pathsBetweenCommits(root, head, current.state.Head)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pathsDifferingFromCommit(root, head, between, current)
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
	between, err := pathsBetweenCommits(repo, commits[0], current.state.Head)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pathsDifferingFromCommit(repo, commits[0], between, current)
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

// Results of one command are judged in order of completion and the last one on
// current content decides. Only a receipt that cannot decide may be left out.
func TestReceiptsBeforeAProvenSuccessNeedNoComparison(t *testing.T) {
	repo, commits := commitComparisonLab(t)
	present, err := captureWorkState(repo)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	receipt := func(command, outcome string, state workstate.State, changed ...string) commandreceipt.WorktreeProof {
		clock = clock.Add(time.Second)
		return commandreceipt.WorktreeProof{Command: command, Outcome: outcome, State: state, ChangedDuringRun: changed, CompletedAt: clock}
	}
	at := func(commit int) workstate.State { return workstate.State{Head: commits[commit]} }
	calls := countGitCalls(t, "diff", "diff-tree")
	for _, test := range []struct {
		name     string
		receipts []commandreceipt.WorktreeProof
		// kept are the indexes of the receipts that stay, in their order.
		kept []int
		// commits is the number of other commits that need a comparison.
		commits int
	}{
		{"older runs of the proven command", []commandreceipt.WorktreeProof{
			receipt("test", "success", at(0)), receipt("test", "failure", at(1)), receipt("test", "failure", present.state), receipt("test", "success", present.state),
		}, []int{3}, 0},
		{"another command", []commandreceipt.WorktreeProof{
			receipt("lint", "success", at(1)), receipt("test", "success", at(0)), receipt("test", "success", present.state),
		}, []int{0, 2}, 1},
		{"a later run at another commit", []commandreceipt.WorktreeProof{
			receipt("test", "success", present.state), receipt("test", "failure", at(1)),
		}, []int{0, 1}, 1},
		{"a failure on the present content", []commandreceipt.WorktreeProof{
			receipt("test", "success", at(1)), receipt("test", "failure", present.state),
		}, []int{0, 1}, 1},
		{"a run that changed files", []commandreceipt.WorktreeProof{
			receipt("test", "success", at(1)), receipt("test", "success", present.state, "edited"),
		}, []int{0, 1}, 1},
		{"a success on earlier content", []commandreceipt.WorktreeProof{
			receipt("test", "success", at(1)), receipt("test", "success", at(2)),
		}, []int{0, 1}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			current, err := captureWorkState(repo)
			if err != nil {
				t.Fatal(err)
			}
			before := calls()
			got := currentReceipts(repo, test.receipts, current)
			compared := map[string]struct{}{}
			for head := range current.differs {
				if head != current.state.Head {
					compared[head] = struct{}{}
				}
			}
			if len(compared) != test.commits || (calls() > before) != (test.commits > 0) {
				t.Fatalf("compared %d commits with %d Git processes, want %d commits", len(compared), calls()-before, test.commits)
			}
			if len(got) != len(test.kept) {
				t.Fatalf("%d receipts left, want %d: %+v", len(got), len(test.kept), got)
			}
			for index, kept := range test.kept {
				want := test.receipts[kept]
				stale, err := changedSince(repo, want.State, current)
				if err != nil {
					t.Fatal(err)
				}
				if !got[index].proof.CompletedAt.Equal(want.CompletedAt) || !slices.Equal(got[index].stale, stale) {
					t.Fatalf("receipt %d = %+v, want %+v changed since in %q", index, got[index], want, stale)
				}
			}
		})
	}
}

// The commits worth a comparison are those of receipts that can still decide.
func TestSettledReceiptsDoNotUseUpTheComparedCommits(t *testing.T) {
	repo, commits := commitComparisonLab(t)
	present, err := captureWorkState(repo)
	if err != nil {
		t.Fatal(err)
	}
	receipts := []commandreceipt.WorktreeProof{{Command: "lint", Outcome: "success", State: workstate.State{Head: commits[0]}}}
	for index := range maxProofHeads {
		receipts = append(receipts, commandreceipt.WorktreeProof{Command: "test", Outcome: "success", State: workstate.State{Head: strings.Repeat(strconv.Itoa(index+1), 40)}})
	}
	receipts = append(receipts, commandreceipt.WorktreeProof{Command: "test", Outcome: "success", State: present.state})
	got := currentReceipts(repo, receipts, present)
	if len(got) != 2 || got[0].proof.Command != "lint" || !slices.Contains(got[0].stale, "edited") {
		t.Fatalf("the older run of the other command was not judged: %+v", got)
	}
}

// A file that left the index still holds what a commit held. Looking for such
// files costs Git processes only where one can exist, and once per commit.
func TestFilesGitStoppedTrackingAreComparedOncePerCommit(t *testing.T) {
	repo, commits := commitComparisonLab(t)
	current, err := captureWorkState(repo)
	if err != nil {
		t.Fatal(err)
	}
	calls := countGitCalls(t, "ls-tree", "hash-object")
	// The second commit added the file, and `git rm --cached` dropped it.
	for index, want := range []bool{true, false, false} {
		for range 3 {
			changed, err := changedSince(repo, workstate.State{Head: commits[index]}, current)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(changed, "added") != want || !slices.Contains(changed, "untracked") || !slices.Contains(changed, "staged") {
				t.Fatalf("changed since commit %d: %q", index, changed)
			}
		}
	}
	// The first commit lacks the file, so nothing is hashed for it.
	if calls() != 5 {
		t.Fatalf("%d Git processes, want one listing for each commit and one hash for two", calls())
	}
	if err := os.WriteFile(filepath.Join(repo, "added"), []byte("other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	later, err := captureWorkState(repo)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := changedSince(repo, workstate.State{Head: commits[2]}, later); err != nil || !slices.Contains(changed, "added") {
		t.Fatalf("an edited copy counts as unchanged: %q, %v", changed, err)
	}

	runGitGuardTestCommand(t, "-C", repo, "add", "-A")
	runGitGuardTestCommand(t, "-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "--quiet", "-m", "all")
	if err := os.WriteFile(filepath.Join(repo, "brand new"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clean, err := captureWorkState(repo)
	if err != nil {
		t.Fatal(err)
	}
	before := calls()
	if _, err := changedSince(repo, workstate.State{Head: commits[1]}, clean); err != nil || calls() != before {
		t.Fatalf("a new file that no commit holds cost %d Git processes (%v)", calls()-before, err)
	}
}
