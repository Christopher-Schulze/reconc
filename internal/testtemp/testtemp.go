// Package testtemp gives test processes a temporary directory of their own.
//
// go test records every file access of a package's tests for its test cache
// and, when it looks a cached result up again, resolves each recorded path
// component by component. On macOS the default temporary directory lies eight
// components deep behind the /var symlink, and the largest test packages
// record hundreds of thousands of accesses under it, so those lookups would
// take most of a warm test run. A private root directly under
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
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/gitexec"
)

// UseShortRoot points TMPDIR of this process and its children at an empty
// private directory, on macOS under /private/tmp, and returns the call that
// removes it after the tests have run and notes their processor time. It acts only in the
// process that go test started: test binaries that tests start again as helpers or fake
// servers, often with a rebuilt environment, keep the default and never leave a
// root behind. On Windows the returned call only notes the time.
func UseShortRoot() (cleanup func() error, err error) {
	none := func() error { return nil }
	log := testLogPath(os.Args[1:])
	if !startedByGoTest(os.Args[1:]) {
		return none, nil
	}
	parent := ""
	switch runtime.GOOS {
	case "windows":
		return recordUsage, nil
	case "darwin":
		parent = "/private/tmp"
	}
	name, err := packageName()
	if err != nil {
		return nil, fmt.Errorf("name the temporary root: %w", err)
	}
	if part := os.Getenv(partEnv); part != "" {
		name += "-" + part
	}
	if parent == "" {
		parent = os.TempDir()
	}
	root, release, err := claimRoot(parent, name)
	if err != nil {
		return nil, fmt.Errorf("create short temporary root: %w", err)
	}
	// New files take the group of their directory, which is wheel here. Without
	// membership in it the system drops setgid bits, unlike in the default root.
	if err := os.Chown(root, -1, os.Getgid()); err != nil {
		return nil, errors.Join(fmt.Errorf("set group of short temporary root: %w", err), release())
	}
	if err := os.Setenv("TMPDIR", root); err != nil {
		return nil, errors.Join(fmt.Errorf("set TMPDIR: %w", err), release())
	}
	if runtime.GOOS == "darwin" {
		if err := useDirectGit(root); err != nil {
			return nil, errors.Join(fmt.Errorf("find Git: %w", err), release())
		}
	}
	if err := useSmallRepositories(root); err != nil {
		return nil, errors.Join(fmt.Errorf("prepare Git: %w", err), release())
	}
	if err := reuseGoTools(root); err != nil {
		return nil, errors.Join(err, release())
	}
	packageRoot = root
	return func() error { return errors.Join(recordUsage(), compactLog(log, root), boundStore(), release()) }, nil
}

// partEnv names the part of a package that runs in several processes at the same time, so each
// part has the same root in every run.
const partEnv = "RECONC_TEST_PART"

// packageRoot is the root of this process. It is empty without one.
var packageRoot string

// useSmallRepositories lets git init and git clone start without sample hooks, and with the
// upkeep off that git commit would start as a second process every time.
func useSmallRepositories(root string) error {
	template := filepath.Join(root, "git-template")
	return errors.Join(os.MkdirAll(filepath.Join(template, "hooks"), 0o755), os.Mkdir(filepath.Join(template, "info"), 0o755),
		os.WriteFile(filepath.Join(template, "info", "exclude"), nil, 0o644),
		os.WriteFile(filepath.Join(template, "config"), []byte("[maintenance]\n\tauto = false\n"), 0o644),
		os.Setenv("GIT_TEMPLATE_DIR", template))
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
	if info, err := os.Stat(helpers); err != nil || !info.IsDir() {
		return nil
	}
	return errors.Join(os.Mkdir(directory, 0o700), os.Symlink(program, filepath.Join(directory, "git")),
		os.Setenv("GIT_EXEC_PATH", helpers),
		os.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH")))
}

// startedByGoTest tells the process that go test started from one that a test started again:
// go test gives this flag to every test program, with and without a test log.
func startedByGoTest(arguments []string) bool {
	return slices.Contains(arguments, "-test.paniconexit0") || testLogPath(arguments) != ""
}

// compactLog does nothing in a run that go test does not keep, which has no log.
func compactLog(log, root string) error {
	if log == "" {
		return nil
	}
	return compactTestLog(log, root)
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
	// The same place in every run, like the root. Without a root of its own it is a new one.
	home := filepath.Join(os.TempDir(), "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		if home, err = os.MkdirTemp("", "reconc-test-home-"); err != nil {
			return nil, fmt.Errorf("create private test home: %w", err)
		}
	}
	cleanup = func() error { return os.RemoveAll(home) }
	for _, name := range []string{"HOME", "USERPROFILE", privateHomeEnv} {
		if err := os.Setenv(name, home); err != nil {
			return cleanup, fmt.Errorf("set private test home: %w", err)
		}
	}
	if err := quietGo(home); err != nil {
		return cleanup, err
	}
	// Exported locations would lead out of the private home.
	for _, name := range []string{"RECONC_HOME", "RECONC_CLAUDE_STATE_DIR", "CLAUDE_CONFIG_DIR", "CODEX_HOME", "KIMI_CODE_HOME"} {
		if err := os.Unsetenv(name); err != nil {
			return cleanup, fmt.Errorf("clear %s: %w", name, err)
		}
	}
	return cleanup, nil
}

// quietGo turns the usage statistics of the go command off in home, the new home directory of a
// test, which is set already. In a new home go starts a process for them that can still write
// while the test removes the directory. Settings outside of home belong to a person and stay.
func quietGo(home string) error {
	config, err := os.UserConfigDir()
	if err != nil {
		return fmt.Errorf("find the settings of Go: %w", err)
	}
	if relative, err := filepath.Rel(home, config); err != nil || !filepath.IsLocal(relative) {
		return nil
	}
	directory := filepath.Join(config, "go", "telemetry")
	if err := errors.Join(os.MkdirAll(directory, 0o700), os.WriteFile(filepath.Join(directory, "mode"), []byte("off 2026-01-01\n"), 0o600)); err != nil {
		return fmt.Errorf("turn the statistics of Go off: %w", err)
	}
	return nil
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
// small module, because its threads wait for each other, and is no faster. They also
// collect no garbage below the memory limit: a compiler or linker for such a module ends
// long before it has used that much, and collecting costs a tenth of its time. And go test
// does not vet these projects first, which would take as long as the test itself; see WithVet. The
// running test keeps its own settings, which it has read already.
func calmChildren() error {
	for _, entry := range childSettings {
		name, value, _ := strings.Cut(entry, "=")
		if os.Getenv(name) != "" {
			continue
		}
		if err := os.Setenv(name, value); err != nil {
			return err
		}
		calmed = append(calmed, entry)
	}
	// The tests are built without cgo, but their projects can use it as everywhere.
	buildsWithoutCgo = os.Getenv("CGO_ENABLED") == "0"
	return os.Unsetenv("CGO_ENABLED")
}

// WithVet gives the Go commands of a test the settings that they have for everybody, and go
// test vets each project first. The central tests of a package use it.
func WithVet(t *testing.T) {
	t.Helper()
	t.Setenv("GOFLAGS", "")
	if err := os.Unsetenv("GOFLAGS"); err != nil {
		t.Fatal(err)
	}
}

var (
	childSettings = []string{"GOMAXPROCS=1", "GOGC=off", "GOMEMLIMIT=512MiB", "GOFLAGS=-vet=off"}
	calmed        []string

	buildsWithoutCgo bool
)

// BuildEnvironment is for a test that builds Reconc itself. That is no small
// module, and with one processor an empty build cache costs minutes.
func BuildEnvironment() []string {
	environment := slices.DeleteFunc(os.Environ(), func(entry string) bool { return slices.Contains(calmed, entry) })
	if buildsWithoutCgo {
		environment = append(environment, "CGO_ENABLED=0")
	}
	return environment
}

func mainWithSetup(useRoot, setup func() (func() error, error), run func() int, diagnostics io.Writer) int {
	if err := calmChildren(); err != nil {
		fmt.Fprintln(diagnostics, err)
		return 1
	}
	// A test process holds little and ends soon, so it can let more garbage pile up.
	if os.Getenv("GOGC") == "" || slices.Contains(calmed, "GOGC=off") {
		debug.SetGCPercent(400)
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
