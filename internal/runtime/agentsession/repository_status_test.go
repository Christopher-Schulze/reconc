//go:build !windows

package agentsession

import (
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/gitexec"
)

// recordDirectories lets Git write its record of the directories into the
// index. Older directories make the record usable at once, because Git does
// not trust one that changed in the same moment.
func recordDirectories(t *testing.T, repo string) {
	t.Helper()
	old := time.Now().Add(-time.Hour)
	if err := filepath.WalkDir(repo, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == filepath.Join(repo, ".git") {
			return filepath.SkipDir
		}
		if entry.IsDir() {
			return os.Chtimes(path, old, old)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	runGitGuardTestCommand(t, "-C", repo, "update-index", "--force-untracked-cache")
	runGitGuardTestCommand(t, "-C", repo, "status")
}

// requireExactStatus compares every shorter way to a status with the text of
// one process that opens every directory.
func requireExactStatus(t *testing.T, repo string) {
	t.Helper()
	status := map[string]string{}
	for _, untracked := range []string{"all", "normal"} {
		want, err := gitCommandOutput(repo, statusArguments(untracked)...)
		if err != nil {
			t.Fatal(err)
		}
		status[untracked] = want
		got, err := statusFromDirectoryRecord(repo, untracked)
		if err != nil || got != want {
			t.Fatalf("%s, %v\ngot  %q\nwant %q", untracked, err, got, want)
		}
	}
	scan := &stopPolicyScanCache{}
	complete, ok := scan.withUntrackedFiles(repo, stopPolicyGitSnapshot{Status: status["normal"], StatusMode: "normal", StatusOK: true})
	if !ok || complete.Status != status["all"] || complete.StatusMode != "all" {
		t.Fatalf("files of untracked directories, complete %t\ngot  %q\nwant %q", ok, complete.Status, status["all"])
	}
}

func TestTheDirectoryRecordKeepsTheStatusExact(t *testing.T) {
	repo := t.TempDir()
	gitInitHelper(t, repo)
	git := func(args ...string) { t.Helper(); runGitGuardTestCommand(t, append([]string{"-C", repo}, args...)...) }
	write := func(paths ...string) {
		t.Helper()
		for _, path := range paths {
			writeFixtureFile(t, filepath.Join(repo, filepath.FromSlash(path)), path+"\n")
		}
	}
	for directory := range 6 {
		for file := range 12 {
			write(fmt.Sprintf("deep/%d/inner/%d.go", directory, file), fmt.Sprintf("wide/%d-%d.txt", directory, file))
		}
	}
	write("gone/a", "gone/b", "becomes-file/a", "becomes-directory", "renamed", "both", "Case/Name.txt",
		"odd/:(top)x", "odd/[ab]*?.txt", "odd/ leading and trailing ", "odd/line\nbreak", "odd/ünïcödé.txt", "-option",
		"decomposed-u\u0308/a", "decomposed-u\u0308/b")
	writeFixtureFile(t, filepath.Join(repo, ".gitignore"), "*.log\n/ignored/\n!keep.log\nbuild/\n")
	writeFixtureFile(t, filepath.Join(repo, "deep", ".gitignore"), "*.tmp\n!2/\n")
	git("add", "-A")
	git("commit", "-qm", "tracked")
	recordDirectories(t, repo)
	requireExactStatus(t, repo)

	source := t.TempDir()
	gitInitHelper(t, source)
	git("-c", "protocol.file.allow=always", "submodule", "--quiet", "add", source, "module")
	git("commit", "-qm", "module")
	write("module/untracked-in-module")
	writeFixtureFile(t, filepath.Join(repo, ".git", "info", "exclude"), "excluded*\n")
	write("excluded-by-info", "ignored/x", "ignored/keep.log", "a.log", "keep.log", "deep/1/x.tmp", "deep/2/x.tmp", "deep/3/build/x",
		"deep/4/new/one", "deep/4/new/two/three", "new/only.log", "new/nested/only.log", "partly/x.log", "partly/x.txt",
		"odd/:(literal)y", "odd/new\nline", "odd/ñ", "zz", "wide/new", "Case/other", "decomposed-u\u0308/o\u0308", "new-o\u0308/a")
	for _, directory := range []string{"empty", "deep/5/empty/below", "partly/empty"} {
		if err := os.MkdirAll(filepath.Join(repo, filepath.FromSlash(directory)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, nested := range []string{"nested", "deep/0/nested", "nested-empty"} {
		if err := os.MkdirAll(filepath.Join(repo, filepath.FromSlash(nested)), 0o755); err != nil {
			t.Fatal(err)
		}
		gitInitHelper(t, filepath.Join(repo, filepath.FromSlash(nested)))
	}
	write("nested/file", "deep/0/nested/file")
	for _, path := range []string{"gone", "becomes-file", "becomes-directory", "deep/5/inner/3.go"} {
		if err := os.RemoveAll(filepath.Join(repo, filepath.FromSlash(path))); err != nil {
			t.Fatal(err)
		}
	}
	write("becomes-file", "becomes-directory/x", "deep/2/inner/7.go")
	writeFixtureFile(t, filepath.Join(repo, "deep", "2", "inner", "8.go"), "changed\n")
	for link, target := range map[string]string{"link-to-directory": "deep", "deep/link": "../wide", "dangling": "nowhere"} {
		if err := os.Symlink(target, filepath.Join(repo, filepath.FromSlash(link))); err != nil {
			t.Fatal(err)
		}
	}
	git("mv", "renamed", "wide/renamed")
	git("rm", "--cached", "-q", "both")
	write("intended", "staged")
	git("add", "-N", "intended")
	git("add", "staged")
	requireExactStatus(t, repo)
	recordDirectories(t, repo)
	write("deep/4/new/two/four", "partly/y.log", "wide/another", "ignored/z")
	writeFixtureFile(t, filepath.Join(repo, "deep", ".gitignore"), "*.tmp\n")
	if err := os.Remove(filepath.Join(repo, "keep.log")); err != nil {
		t.Fatal(err)
	}
	requireExactStatus(t, repo)
}

func TestTheDirectoryRecordKeepsTheStatusExactInRandomRepositories(t *testing.T) {
	for seed := range uint64(6) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(seed, 1))
			repo := t.TempDir()
			gitInitHelper(t, repo)
			names := []string{"a", "b", "c.go", "d.log", "e", "F", "build", "g h", "[i]"}
			path := func() string {
				parts := make([]string, 1+random.IntN(5))
				for index := range parts {
					parts[index] = names[random.IntN(len(names))]
				}
				return filepath.Join(parts...)
			}
			change := func(count int) {
				for range count {
					full := filepath.Join(repo, path())
					switch random.IntN(10) {
					case 0:
						_ = os.RemoveAll(full)
					case 1:
						_ = os.MkdirAll(full, 0o755)
					case 2:
						body := []string{"*.log\n", "build\n", "!d.log\n", "/a\n", "b/\n", "*\n!c.go\n!*/\n"}[random.IntN(6)]
						_ = os.MkdirAll(filepath.Dir(full), 0o755)
						_ = os.WriteFile(filepath.Join(filepath.Dir(full), ".gitignore"), []byte(body), 0o644)
					default:
						_ = os.MkdirAll(filepath.Dir(full), 0o755)
						_ = os.WriteFile(full, fmt.Appendf(nil, "%d\n", random.IntN(3)), 0o644)
					}
				}
			}
			commits := []string{}
			for range 3 {
				change(60)
				runGitGuardTestCommand(t, "-C", repo, "add", "-A")
				runGitGuardTestCommand(t, "-C", repo, "commit", "--quiet", "--allow-empty", "-m", "base")
				head, err := gitCommandOutput(repo, "rev-parse", "HEAD")
				if err != nil {
					t.Fatal(err)
				}
				commits = append(commits, strings.TrimSpace(head))
			}
			change(20)
			recordDirectories(t, repo)
			change(40)
			requireExactStatus(t, repo)
			requireCommitComparison(t, repo, commits)
			if random.IntN(2) == 0 {
				runGitGuardTestCommand(t, "-C", repo, "add", "-A")
				change(20)
				requireExactStatus(t, repo)
				requireCommitComparison(t, repo, commits)
			}
		})
	}
}

// A large repository with the record is answered from it, one without it and a
// small one are not, and the text is the same.
func TestOnlyALargeIndexUsesTheDirectoryRecord(t *testing.T) {
	repo := t.TempDir()
	gitInitHelper(t, repo)
	writeFixtureFile(t, filepath.Join(repo, "new", "file"), "new\n")
	calls := recordGitStatusCalls(t)
	small, err := repositoryStatus(repo, "all")
	if err != nil || small != "?? new/file\x00" {
		t.Fatalf("small repository: %q, %v", small, err)
	}
	if call := calls(); len(call) != 1 || strings.Contains(call[0], "untrackedCache=keep") {
		t.Fatalf("small repository: %q", call)
	}
	var entries strings.Builder
	for file := range 30_000 {
		fmt.Fprintf(&entries, "100644 e69de29bb2d1d6434b8b29ae775ad8c2e48c5391\tdirectory-%d/with/a/longer/path/to/file-%d.txt\n", file%300, file)
	}
	command := exec.Command("git", "-C", repo, "update-index", "--index-info")
	command.Stdin = strings.NewReader(entries.String())
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	want, err := gitCommandOutput(repo, statusArguments("all")...)
	if err != nil {
		t.Fatal(err)
	}
	calls()
	got, err := repositoryStatus(repo, "all")
	if err != nil || got != want {
		t.Fatalf("large repository: equal %t, %v", got == want, err)
	}
	if call := calls(); len(call) != 1 || !strings.Contains(call[0], "untrackedCache=keep") {
		t.Fatalf("large repository: %q", call)
	}
	if !LacksDirectoryRecord(repo) {
		t.Fatal("a large repository without the record gets no advice")
	}
	recordDirectories(t, repo)
	if LacksDirectoryRecord(repo) {
		t.Fatal("the record was not found")
	}
	calls()
	// A policy below the top keeps the complete listing.
	below := filepath.Join(repo, "new")
	if _, err := repositoryStatus(below, "all"); err != nil {
		t.Fatal(err)
	}
	if call := calls(); len(call) != 1 || strings.Contains(call[0], "untrackedCache=keep") {
		t.Fatalf("policy below the top: %q", call)
	}
}

// Git really skips directories that did not change.
func TestTheDirectoryRecordSparesUnchangedDirectories(t *testing.T) {
	repo := t.TempDir()
	gitInitHelper(t, repo)
	for directory := range 20 {
		writeFixtureFile(t, filepath.Join(repo, fmt.Sprint("directory-", directory), "file"), "x\n")
	}
	runGitGuardTestCommand(t, "-C", repo, "add", "-A")
	recordDirectories(t, repo)
	writeFixtureFile(t, filepath.Join(repo, "directory-7", "new"), "x\n")
	opened := func(setting string) string {
		trace := filepath.Join(t.TempDir(), "trace")
		command := gitexec.CommandContext(t.Context(), repo, nil, append([]string{"-c", "core.untrackedCache=" + setting}, statusArguments("normal")...)...)
		command.Env = append(command.Env, "GIT_TRACE2_PERF="+trace)
		if output, err := command.CombinedOutput(); err != nil || !strings.Contains(string(output), "?? directory-7/new\x00") {
			t.Fatalf("%q, %v", output, err)
		}
		body, err := os.ReadFile(trace)
		if err != nil {
			t.Fatal(err)
		}
		_, count, _ := strings.Cut(string(body), "opendir:")
		count, _, _ = strings.Cut(count, "\n")
		return strings.TrimSpace(count)
	}
	if count := opened("keep"); count == "" {
		t.Skip("this Git does not report opened directories")
	} else if count != "1" {
		t.Fatalf("opened %s directories, want 1", count)
	}
	if count := opened("false"); count != "" {
		t.Fatalf("the record was used although it is off: %s", count)
	}
}
