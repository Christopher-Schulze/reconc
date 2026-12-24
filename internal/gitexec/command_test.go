package gitexec

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCommandContextSanitizesAmbientGitEnvironment(t *testing.T) {
	hostile := map[string]string{
		"GIT_DIR":                         "foreign-git-dir",
		"GIT_WORK_TREE":                   "foreign-work-tree",
		"GIT_INDEX_FILE":                  "foreign-index",
		"GIT_COMMON_DIR":                  "foreign-common-dir",
		"GIT_OBJECT_DIRECTORY":            "foreign-objects",
		"GIT_CONFIG_GLOBAL":               "foreign-config",
		"GIT_CONFIG_COUNT":                "1",
		"GIT_CONFIG_KEY_0":                "core.hooksPath",
		"GIT_CONFIG_VALUE_0":              "foreign-hooks",
		"GIT_TERMINAL_PROMPT":             "1",
		"GIT_OPTIONAL_LOCKS":              "1",
		"GIT_DISCOVERY_ACROSS_FILESYSTEM": "1",
		"LC_ALL":                          "hostile-locale",
	}
	for key, value := range hostile {
		t.Setenv(key, value)
	}
	command := CommandContext(context.Background(), t.TempDir(), nil, "status", "--short")
	if command.WaitDelay != gitOutputWait || command.Cancel == nil {
		t.Fatalf("Git cancellation policy = delay %s cancel %t", command.WaitDelay, command.Cancel != nil)
	}
	environment := environmentMap(command.Env)
	want := map[string]string{
		"GIT_TERMINAL_PROMPT": "0",
		"GIT_OPTIONAL_LOCKS":  "0",
		"GIT_LFS_SKIP_SMUDGE": "1",
		"GIT_PAGER":           "cat",
		"LC_ALL":              "C",
	}
	for key, value := range want {
		if environment[key] != value {
			t.Fatalf("%s = %q, want %q", key, environment[key], value)
		}
	}
	for key := range hostile {
		if _, safe := want[key]; safe {
			continue
		}
		if _, found := environment[key]; found {
			t.Fatalf("hostile environment key %s survived", key)
		}
	}
	wantPrefix := []string{
		"git", "--no-optional-locks", "-c", "core.fsmonitor=false",
		"-c", "core.untrackedCache=false", "-c", "core.hooksPath=",
	}
	if len(command.Args) < len(wantPrefix) {
		t.Fatalf("Git argv is truncated: %v", command.Args)
	}
	for index, value := range wantPrefix {
		if gitArgument(command.Args, index) != value {
			t.Fatalf("Git argv[%d] = %q, want %q", index, command.Args[index], value)
		}
	}
}

// gitArgument compares argv[0] by program name: on macOS a command may run
// the developer-directory git behind the /usr/bin/git shim by absolute path.
func gitArgument(args []string, index int) string {
	if index == 0 {
		return filepath.Base(args[0])
	}
	return args[index]
}

func TestConfigurationIsReadFromTheRepositoryAlone(t *testing.T) {
	for _, args := range [][]string{{"config", "--get", "alias.x"}, {"diff", "--no-index", "old", "new"}} {
		environment := environmentMap(CommandContext(context.Background(), t.TempDir(), nil, args...).Env)
		if environment["GIT_CONFIG_NOSYSTEM"] != "1" || environment["GIT_CONFIG_GLOBAL"] != os.DevNull {
			t.Fatalf("git %v sees the configuration of the user: %v", args, environment)
		}
	}
}

func TestConfigAwareCommandContextPreservesArgumentsAndCancellation(t *testing.T) {
	command := ConfigAwareCommandContext(context.Background(), "-C", "repository", "config", "core.hooksPath")
	want := []string{"git", "-C", "repository", "config", "core.hooksPath"}
	if len(command.Args) != len(want) {
		t.Fatalf("config-aware Git argv = %v", command.Args)
	}
	for index := range want {
		if gitArgument(command.Args, index) != want[index] {
			t.Fatalf("config-aware Git argv[%d] = %q, want %q", index, command.Args[index], want[index])
		}
	}
	if command.WaitDelay != gitOutputWait || command.Cancel == nil {
		t.Fatalf("config-aware cancellation policy = delay %s cancel %t", command.WaitDelay, command.Cancel != nil)
	}
}

func TestCommandContextIgnoresForeignRepositoryState(t *testing.T) {
	target := createGitInspectionRepository(t, "target.txt", "target\n")
	foreign := createGitInspectionRepository(t, "foreign.txt", "foreign\n")
	targetHead := runGitInspectionTest(t, target, "rev-parse", "HEAD")
	targetTree := runGitInspectionTest(t, target, "rev-parse", "HEAD^{tree}")
	foreignHead := runGitInspectionTest(t, foreign, "rev-parse", "HEAD")
	if targetHead == foreignHead {
		t.Fatal("test repositories unexpectedly have the same HEAD")
	}
	globalConfig := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(globalConfig, []byte("[alias]\n\tinjected = status\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hostile := map[string]string{
		"GIT_DIR":                          filepath.Join(foreign, ".git"),
		"GIT_WORK_TREE":                    foreign,
		"GIT_INDEX_FILE":                   filepath.Join(foreign, ".git", "index"),
		"GIT_COMMON_DIR":                   filepath.Join(foreign, ".git"),
		"GIT_OBJECT_DIRECTORY":             filepath.Join(foreign, ".git", "objects"),
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": filepath.Join(foreign, ".git", "objects"),
		"GIT_CONFIG_GLOBAL":                globalConfig,
		"GIT_CONFIG_COUNT":                 "1",
		"GIT_CONFIG_KEY_0":                 "alias.in-memory",
		"GIT_CONFIG_VALUE_0":               "status",
	}
	for key, value := range hostile {
		t.Setenv(key, value)
	}
	if head := runGitInspectionTest(t, target, "rev-parse", "HEAD"); head != targetHead {
		t.Fatalf("HEAD = %q, want target %q", head, targetHead)
	}
	if tree := runGitInspectionTest(t, target, "rev-parse", "HEAD^{tree}"); tree != targetTree {
		t.Fatalf("tree = %q, want target %q", tree, targetTree)
	}
	if index := runGitInspectionTest(t, target, "ls-files", "-z"); index != "target.txt\x00" {
		t.Fatalf("index = %q, want target index", index)
	}
	common := runGitInspectionTest(t, target, "rev-parse", "--git-common-dir")
	if !filepath.IsAbs(common) {
		common = filepath.Join(target, common)
	}
	if filepath.Clean(common) != filepath.Join(target, ".git") {
		t.Fatalf("common directory = %q, want target .git", common)
	}
	assertGitConfigMissing(t, target, "alias.injected")
	assertGitConfigMissing(t, target, "alias.in-memory")
}

func createGitInspectionRepository(t *testing.T, name, body string) string {
	t.Helper()
	repository := t.TempDir()
	runGitInspectionTest(t, repository, "init", "--quiet")
	if err := os.WriteFile(filepath.Join(repository, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitInspectionTest(t, repository, "add", "--", name)
	runGitInspectionTest(
		t, repository,
		"-c", "user.name=reconc-test", "-c", "user.email=reconc-test@example.com",
		"commit", "--quiet", "-m", "initial",
	)
	return repository
}

func runGitInspectionTest(t *testing.T, repository string, args ...string) string {
	t.Helper()
	command := CommandContext(context.Background(), repository, nil, args...)
	output, err := command.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(output))
}

func assertGitConfigMissing(t *testing.T, repository, key string) {
	t.Helper()
	command := CommandContext(context.Background(), repository, nil, "config", "--get", key)
	output, err := command.CombinedOutput()
	var exitError *exec.ExitError
	if !errors.As(err, &exitError) || exitError.ExitCode() != 1 {
		t.Fatalf("git config --get %s: err=%v output=%q", key, err, output)
	}
}

func environmentMap(entries []string) map[string]string {
	environment := make(map[string]string, len(entries))
	for _, entry := range entries {
		key, value, found := strings.Cut(entry, "=")
		if found {
			environment[strings.ToUpper(key)] = value
		}
	}
	return environment
}

func TestIndexFileNamesTheIndexGitCommandsRead(t *testing.T) {
	repository := createGitInspectionRepository(t, "tracked.txt", "one\n")
	gitDir, err := filepath.EvalSymlinks(filepath.Join(repository, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repository, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if index, ok := IndexFile(filepath.Join(repository, "sub")); !ok || index != filepath.Join(gitDir, "index") {
		t.Fatalf("checkout index = %q, %t", index, ok)
	}
	worktree := filepath.Join(t.TempDir(), "linked")
	runGitInspectionTest(t, repository, "worktree", "add", "--quiet", worktree)
	index, ok := IndexFile(worktree)
	if !ok || filepath.Dir(filepath.Dir(index)) != filepath.Join(gitDir, "worktrees") || filepath.Base(index) != "index" {
		t.Fatalf("linked worktree index = %q, %t", index, ok)
	}
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "added.txt"), []byte("added\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitInspectionTest(t, worktree, "add", "--", "added.txt")
	if after, err := os.ReadFile(index); err != nil || string(after) == string(before) {
		t.Fatalf("staging in the linked worktree did not change %s: %v", index, err)
	}
	commitIndex := filepath.Join(gitDir, "index.lock")
	if err := os.WriteFile(commitIndex, before, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_INDEX_FILE", commitIndex)
	if index, ok := IndexFile(repository); !ok || index != commitIndex {
		t.Fatalf("commit hook index = %q, %t", index, ok)
	}
	foreign := filepath.Join(t.TempDir(), "index")
	if err := os.WriteFile(foreign, before, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_INDEX_FILE", foreign)
	if index, ok := IndexFile(repository); !ok || index != filepath.Join(gitDir, "index") {
		t.Fatalf("foreign GIT_INDEX_FILE index = %q, %t", index, ok)
	}
}

func TestOutputThatArrivesLateIsNotLost(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell")
	}
	command := exec.CommandContext(context.Background(), "sh", "-c", "(sleep 0.6; echo late) &")
	configureGitCommand(command)
	output, err := command.Output()
	if err != nil || strings.TrimSpace(string(output)) != "late" {
		t.Fatalf("output = %q, %v", output, err)
	}
}
