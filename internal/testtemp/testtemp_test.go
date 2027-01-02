package testtemp

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Only the top-level process of a cacheable go test run receives the test log
// flag; re-executed helper binaries never do.
func TestTestLogPathRecognizesOnlyTheGoTestFlag(t *testing.T) {
	for _, test := range []struct {
		arguments []string
		want      string
	}{
		{[]string{"-test.paniconexit0", "-test.testlogfile=/tmp/testlog.txt", "-test.timeout=10m0s"}, "/tmp/testlog.txt"},
		{[]string{"-test.testlogfile", "/tmp/testlog.txt"}, "/tmp/testlog.txt"},
		{[]string{"-test.run=^TestMCPGatewayFakeProcess$"}, ""},
		{[]string{"-test.testlogfilex=/tmp/testlog.txt"}, ""},
		{[]string{"-test.testlogfile"}, ""},
		{nil, ""},
	} {
		if got := testLogPath(test.arguments); got != test.want {
			t.Fatalf("testLogPath(%q) = %q, want %q", test.arguments, got, test.want)
		}
	}
}

// The short root and a package's setup are removed on every path, also when
// setup fails after the root exists, and every failure keeps the exit code
// nonzero.
func TestMainWithSetupCleansUpOnEveryPath(t *testing.T) {
	for _, test := range []struct {
		name       string
		rootErr    bool
		setupErr   bool
		cleanupErr bool
		runCode    int
		want       int
		ran        bool
	}{
		{name: "root creation fails", rootErr: true, want: 1},
		{name: "setup fails after creating its directory", setupErr: true, want: 1},
		{name: "setup cleanup fails", cleanupErr: true, want: 1, ran: true},
		{name: "tests fail", runCode: 3, want: 3, ran: true},
		{name: "tests pass", want: 0, ran: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			parent := t.TempDir()
			root := filepath.Join(parent, "root")
			staged := filepath.Join(parent, "staged")
			useRoot := func() (func() error, error) {
				if test.rootErr {
					return nil, errors.New("root unavailable")
				}
				if err := os.Mkdir(root, 0o700); err != nil {
					return nil, err
				}
				return func() error { return os.RemoveAll(root) }, nil
			}
			setup := func() (func() error, error) {
				if err := os.Mkdir(staged, 0o700); err != nil {
					return nil, err
				}
				cleanup := func() error {
					if err := os.RemoveAll(staged); err != nil {
						return err
					}
					if test.cleanupErr {
						return errors.New("cleanup failed")
					}
					return nil
				}
				if test.setupErr {
					return cleanup, errors.New("setup failed")
				}
				return cleanup, nil
			}
			ran := false
			got := mainWithSetup(useRoot, setup, func() int { ran = true; return test.runCode }, io.Discard)
			if got != test.want || ran != test.ran {
				t.Fatalf("exit code %d, ran %t; want %d, %t", got, ran, test.want, test.ran)
			}
			for _, path := range []string{root, staged} {
				if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("%s left behind: %v", path, err)
				}
			}
		})
	}
}

func TestPrivateHomeReplacesEveryLocationOfTheUser(t *testing.T) {
	for _, name := range []string{"HOME", "USERPROFILE", "GOPATH", "GOCACHE", "GOENV", privateHomeEnv} {
		t.Setenv(name, os.Getenv(name))
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv(privateHomeEnv, "")
	t.Setenv("RECONC_HOME", "/somewhere/else")
	cleanup, err := PrivateHome()
	if err != nil {
		t.Fatal(err)
	}
	home := os.Getenv("HOME")
	if _, isSet := os.LookupEnv("RECONC_HOME"); isSet || home == "" || home != os.Getenv(privateHomeEnv) {
		t.Fatalf("home = %q, RECONC_HOME set = %v", home, isSet)
	}
	if again, err := PrivateHome(); err != nil || again() != nil || os.Getenv("HOME") != home {
		t.Fatalf("a test binary that a test starts again leaves the home of its parent: %v", err)
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("the private home remains: %v", err)
	}
}

// A run with -count=1 has no test log and is a run of go test all the same.
func TestOnlyGoTestStartsARoot(t *testing.T) {
	for _, test := range []struct {
		arguments []string
		want      bool
	}{
		{[]string{"-test.paniconexit0", "-test.testlogfile=/tmp/testlog.txt"}, true},
		{[]string{"-test.paniconexit0", "-test.count=1", "-test.timeout=10m0s"}, true},
		{[]string{"-test.run=^TestHelperProcess$"}, false},
		{nil, false},
	} {
		if got := startedByGoTest(test.arguments); got != test.want {
			t.Errorf("startedByGoTest(%q) = %t", test.arguments, got)
		}
	}
	if err := compactLog("", t.TempDir()); err != nil {
		t.Error(err)
	}
}

// The settings of the person who runs the tests are no part of a test.
func TestGoKeepsTheStatisticsOfAPerson(t *testing.T) {
	home, person := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", person)
	if err := quietGo(home); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" {
		// Here the settings lie below the home directory in any case.
		t.Setenv("HOME", person)
		if err := quietGo(home); err != nil {
			t.Fatal(err)
		}
	}
	if entries, err := os.ReadDir(person); err != nil || len(entries) != 0 {
		t.Errorf("settings of the person: %v %v", entries, err)
	}
}
