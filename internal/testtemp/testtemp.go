// Package testtemp gives test processes a temporary directory of their own.
//
// go test records every file access of a package's tests for its test cache
// and, when it looks a cached result up again, resolves each recorded path
// component by component. On macOS the default temporary directory lies eight
// components deep behind the /var symlink, and the largest test packages
// record hundreds of thousands of accesses under it, so those lookups would
// take most of a warm test run. A fresh private root directly under
// /private/tmp keeps every test path three components shorter and free of
// symlinks. On Linux the root lies in the default temporary directory, which is
// short already. The accesses below it are taken out of the record at the end.
// Only the test process and the children it starts see the new TMPDIR; the go
// command's own TMPDIR, which keys the test cache, stays unchanged.
package testtemp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/gitexec"
)

// UseShortRoot points TMPDIR of this process and its children at a fresh
// private directory, on macOS under /private/tmp, and returns the call that
// removes it after the tests have run and notes their processor time. It acts only in a test process that
// writes a test log, which go test requests from the top-level process of a
// cacheable run: test binaries that tests start again as helpers or fake
// servers, often with a rebuilt environment, keep the default and never leave a
// root behind. On Windows the returned call only notes the time.
func UseShortRoot() (cleanup func() error, err error) {
	none := func() error { return nil }
	log := testLogPath(os.Args[1:])
	if log == "" {
		return none, nil
	}
	parent := ""
	switch runtime.GOOS {
	case "windows":
		return recordUsage, nil
	case "darwin":
		parent = "/private/tmp"
	}
	// The number lets scripts/tests/go-test-all.sh find what an aborted run left.
	root, err := os.MkdirTemp(parent, fmt.Sprintf("reconc-go-test-%d-", os.Getpid()))
	if err != nil {
		return nil, fmt.Errorf("create short temporary root: %w", err)
	}
	// New files take the group of their directory, which is wheel here. Without
	// membership in it the system drops setgid bits, unlike in the default root.
	if err := os.Chown(root, -1, os.Getgid()); err != nil {
		return nil, errors.Join(fmt.Errorf("set group of short temporary root: %w", err), os.RemoveAll(root))
	}
	if err := os.Setenv("TMPDIR", root); err != nil {
		return nil, errors.Join(fmt.Errorf("set TMPDIR: %w", err), os.RemoveAll(root))
	}
	if runtime.GOOS == "darwin" {
		if err := useDirectGit(root); err != nil {
			return nil, errors.Join(fmt.Errorf("find Git: %w", err), os.RemoveAll(root))
		}
	}
	return func() error { return errors.Join(recordUsage(), compactTestLog(log, root), os.RemoveAll(root)) }, nil
}

// useDirectGit puts the real Git before the stand-in of macOS, which looks for
// the developer tools on every call and takes three times as long as most of
// the calls of a test.
func useDirectGit(root string) error {
	program := gitexec.ConfigAwareCommandContext(context.Background()).Args[0]
	if !filepath.IsAbs(program) {
		return nil
	}
	directory := filepath.Join(root, "git-program")
	// Through a link Git does not find what is installed beside it.
	installed := filepath.Dir(filepath.Dir(program))
	helpers := filepath.Join(installed, "libexec", "git-core")
	templates := filepath.Join(installed, "share", "git-core", "templates")
	for _, needed := range []string{helpers, templates} {
		if info, err := os.Stat(needed); err != nil || !info.IsDir() {
			return nil
		}
	}
	return errors.Join(os.Mkdir(directory, 0o700), os.Symlink(program, filepath.Join(directory, "git")),
		os.Setenv("GIT_EXEC_PATH", helpers), os.Setenv("GIT_TEMPLATE_DIR", templates),
		os.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH")))
}

func testLogPath(arguments []string) string {
	for index, argument := range arguments {
		if path, found := strings.CutPrefix(argument, "-test.testlogfile="); found {
			return path
		}
		if argument == "-test.testlogfile" && index+1 < len(arguments) {
			return arguments[index+1]
		}
	}
	return ""
}

// Main runs a package's tests under UseShortRoot and returns the exit code,
// which is nonzero when the root cannot be created or removed.
func Main(testingMain *testing.M) int {
	return MainWithSetup(testingMain, func() (func() error, error) { return nil, nil })
}

// MainWithPrivateHome is Main for a package whose code keeps state below the
// home directory: its tests neither read nor write what belongs to the person who
// runs them. Tests that need a certain home still set HOME themselves.
func MainWithPrivateHome(testingMain *testing.M) int {
	return MainWithSetup(testingMain, PrivateHome)
}

// privateHomeEnv tells a test binary that a test started again to keep the home
// of its parent.
const privateHomeEnv = "RECONC_PRIVATE_TEST_HOME"

// PrivateHome is the setup of MainWithPrivateHome for a package that needs one of
// its own as well. cleanup is never nil without an error.
func PrivateHome() (cleanup func() error, err error) {
	if os.Getenv(privateHomeEnv) != "" {
		return func() error { return nil }, nil
	}
	if err := PinGoLocations(); err != nil {
		return nil, fmt.Errorf("pin Go locations: %w", err)
	}
	home, err := os.MkdirTemp("", "reconc-test-home-")
	if err != nil {
		return nil, fmt.Errorf("create private test home: %w", err)
	}
	cleanup = func() error { return os.RemoveAll(home) }
	for _, name := range []string{"HOME", "USERPROFILE", privateHomeEnv} {
		if err := os.Setenv(name, home); err != nil {
			return cleanup, fmt.Errorf("set private test home: %w", err)
		}
	}
	// Exported locations would lead out of the private home.
	for _, name := range []string{"RECONC_HOME", "RECONC_CLAUDE_STATE_DIR", "CLAUDE_CONFIG_DIR", "CODEX_HOME", "KIMI_CODE_HOME"} {
		if err := os.Unsetenv(name); err != nil {
			return cleanup, fmt.Errorf("clear %s: %w", name, err)
		}
	}
	return cleanup, nil
}

// PinGoLocations keeps the module cache, the build cache and the environment
// file of the real user for go commands that tests start under another home.
func PinGoLocations() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	for name, value := range map[string]string{
		"GOPATH": filepath.Join(home, "go"), "GOCACHE": filepath.Join(cache, "go-build"), "GOENV": filepath.Join(config, "go", "env"),
	} {
		if os.Getenv(name) != "" {
			continue
		}
		if err := os.Setenv(name, value); err != nil {
			return err
		}
	}
	return nil
}

// MainWithSetup runs setup under UseShortRoot, then the package's tests, and
// returns the exit code. setup returns its cleanup as soon as it has created
// anything, together with an error when it fails part way. That cleanup and
// the short root run on every path, so a failed setup leaves nothing behind,
// and any failure makes the exit code nonzero.
func MainWithSetup(testingMain *testing.M, setup func() (cleanup func() error, err error)) int {
	return mainWithSetup(UseShortRoot, setup, testingMain.Run, os.Stderr)
}

// calmChildren gives every Go program that a test starts one processor. The go
// command with several of them needs up to two thirds more processor time for a
// small module, because its threads wait for each other, and is no faster. The
// running test keeps its own number, which it has read already.
func calmChildren() error {
	if os.Getenv("GOMAXPROCS") != "" {
		return nil
	}
	calmed = true
	return os.Setenv("GOMAXPROCS", "1")
}

var calmed bool

// BuildEnvironment is for a test that builds Reconc itself. That is no small
// module, and with one processor an empty build cache costs minutes.
func BuildEnvironment() []string {
	if !calmed {
		return os.Environ()
	}
	return slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "GOMAXPROCS=") })
}

func mainWithSetup(useRoot, setup func() (func() error, error), run func() int, diagnostics io.Writer) int {
	if err := calmChildren(); err != nil {
		fmt.Fprintln(diagnostics, err)
		return 1
	}
	removeRoot, err := useRoot()
	if err != nil {
		fmt.Fprintln(diagnostics, err)
		return 1
	}
	exitCode := 1
	cleanup, err := setup()
	if err != nil {
		fmt.Fprintln(diagnostics, err)
	} else {
		exitCode = run()
	}
	var cleanupErr error
	if cleanup != nil {
		cleanupErr = cleanup()
	}
	if err := errors.Join(cleanupErr, removeRoot()); err != nil {
		fmt.Fprintln(diagnostics, err)
		if exitCode == 0 {
			exitCode = 1
		}
	}
	return exitCode
}
