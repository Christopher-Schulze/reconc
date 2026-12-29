package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"reconc.dev/reconc/internal/testtemp"
)

// The -reconc-cli-test-directory flag names the directory the package run
// staged. Every re-executed test child gets it through cliTestChildFlag,
// reuses that binary instead of staging its own copy, and keeps its state
// under that directory, which the parent removes even when a child exits
// early or is killed. A flag, unlike an environment variable, also reaches
// children whose environment is rebuilt from an allowlist.
var cliTestDirectoryFlag = flag.String("reconc-cli-test-directory", "", "staged directory of the parent test process")

// stagedCLITestDirectory is the staged directory this process uses.
var stagedCLITestDirectory string

// cliTestChildFlag is the argument a re-executed test child needs to reuse
// the staged binary.
func cliTestChildFlag() string {
	return "-reconc-cli-test-directory=" + stagedCLITestDirectory
}

// cliTestParentEnv marks the children of a package run. A child without the flag
// would stage a binary of its own and leave it behind when it exits early.
const cliTestParentEnv = "RECONC_CLI_TEST_PARENT"

// cliSourceDirectory is the directory of this package. The tests start in an
// empty directory instead, because a command without a repository operand
// searches upward from the current one and would find this product repository.
var cliSourceDirectory string

// cliSourceFile names a file relative to the directory of this package.
func cliSourceFile(elements ...string) string {
	return filepath.Join(append([]string{cliSourceDirectory}, elements...)...)
}

func TestMain(testingMain *testing.M) {
	flag.Parse()
	// Package tests act as the operator; TestOperatorAdministrationRequires*
	// restore and exercise the real interactive confirmation.
	confirmOperatorPresence = func(string, io.Writer) error { return nil }
	source, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	name := "reconc"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if parent := stagedParentDirectory(name); parent != "" {
		state, err := os.MkdirTemp(parent, "child-*")
		if err == nil {
			err = configureCLITestProcess(source, parent, state)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(testingMain.Run())
	}
	if os.Getenv(cliTestParentEnv) != "" && *cliTestDirectoryFlag == "" {
		fmt.Fprintln(os.Stderr, "a test started this binary again without cliTestChildFlag()")
		os.Exit(1)
	}
	os.Exit(testtemp.MainWithSetup(testingMain, func() (func() error, error) {
		// The settings of the person who runs the tests decide nothing here.
		removeHome, err := testtemp.PrivateHome()
		if err != nil {
			return removeHome, err
		}
		removeStage, err := stageCLITestBinary(source, name)
		if removeStage == nil {
			return removeHome, err
		}
		return func() error { return errors.Join(removeStage(), removeHome()) }, err
	}))
}

// stageCLITestBinary copies the test binary as name into a fresh directory
// that the package's tests use as staged CLI and state, and enters an empty
// directory in it; the returned cleanup removes that directory.
func stageCLITestBinary(source, name string) (cleanup func() error, err error) {
	directory, err := os.MkdirTemp("", "reconc-cli-test-*")
	if err != nil {
		return nil, err
	}
	cleanup = func() error { return os.RemoveAll(directory) }
	body, err := os.ReadFile(source)
	if err != nil {
		return cleanup, err
	}
	if err := os.WriteFile(filepath.Join(directory, name), body, 0o755); err != nil {
		return cleanup, err
	}
	if cliSourceDirectory, err = os.Getwd(); err != nil {
		return cleanup, err
	}
	empty := filepath.Join(directory, "empty")
	if err := errors.Join(os.Mkdir(empty, 0o755), os.Chdir(empty)); err != nil {
		return cleanup, err
	}
	// A current directory cannot be removed on every system.
	cleanup = func() error { return errors.Join(os.Chdir(cliSourceDirectory), os.RemoveAll(directory)) }
	return cleanup, configureCLITestProcess(source, directory, directory)
}

// stagedParentDirectory returns the parent's staged directory when this
// process is a re-executed child and that binary still exists.
func stagedParentDirectory(name string) string {
	parent := *cliTestDirectoryFlag
	if parent == "" {
		return ""
	}
	if info, err := os.Stat(filepath.Join(parent, name)); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return parent
}

// configureCLITestProcess puts the staged binary on PATH and points Reconc
// state and the user-global Kimi Code and Codex homes at state, a directory
// owned by this process.
func configureCLITestProcess(source, staged, state string) error {
	stagedCLITestDirectory = staged
	values := map[string]string{
		cliTestParentEnv:     "1",
		"RECONC_INSTALL_DIR": staged,
		"RECONC_HOME":        filepath.Join(state, "state"),
		"KIMI_CODE_HOME":     filepath.Join(state, "kimi-code"),
		"CODEX_HOME":         filepath.Join(state, "codex"),
		"PATH":               staged + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	for name, value := range values {
		if err := os.Setenv(name, value); err != nil {
			return err
		}
	}
	// An exported Claude Code directory would lead out of the test homes.
	if err := os.Unsetenv("CLAUDE_CONFIG_DIR"); err != nil {
		return err
	}
	newHookVerificationChildCommand = func(ctx context.Context, _ string, args ...string) *exec.Cmd {
		// Children get an isolated HOME without the Go build cache, so the
		// worker is built here first, where the cache is warm.
		if _, err := stageDSHVerificationWorker(staged); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		childArgs := append([]string{"-test.run=^TestHookVerificationIsolatedChild$", cliTestChildFlag(), "--"}, args...)
		return exec.CommandContext(ctx, source, childArgs...)
	}
	dshVerificationWorker = func() (string, error) {
		return stageDSHVerificationWorker(staged)
	}
	return nil
}

// The generated DSH extension executes its worker directly, which the test
// binary cannot serve, so a real Reconc build is staged once per package run.
var (
	stageDSHVerificationWorkerOnce sync.Once
	stagedDSHVerificationWorkerErr error
)

func stageDSHVerificationWorker(staged string) (string, error) {
	worker := filepath.Join(staged, "reconc-dsh-worker")
	if runtime.GOOS == "windows" {
		worker += ".exe"
	}
	stageDSHVerificationWorkerOnce.Do(func() {
		if info, err := os.Stat(worker); err == nil && info.Mode().IsRegular() {
			return
		}
		_, source, _, ok := runtime.Caller(0)
		if !ok {
			stagedDSHVerificationWorkerErr = fmt.Errorf("resolve the DSH verification worker source")
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		build := exec.CommandContext(ctx, "go", "build", "-o", worker, "./cmd/reconc")
		build.Dir, build.Env = filepath.Clean(filepath.Join(filepath.Dir(source), "..", "..")), testtemp.BuildEnvironment()
		if output, err := build.CombinedOutput(); err != nil {
			stagedDSHVerificationWorkerErr = fmt.Errorf("build the DSH verification worker: %w: %s", err, output)
		}
	})
	return worker, stagedDSHVerificationWorkerErr
}

// A command without a repository operand must not reach the repository that
// holds this package.
func TestPackageTestsStartOutsideTheProductRepository(t *testing.T) {
	current, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(current); err != nil || len(entries) != 0 || repositoryRoot(".") != "." {
		t.Fatalf("tests start in %s with %d entries, %v; the default repository is %s", current, len(entries), err, repositoryRoot("."))
	}
}
