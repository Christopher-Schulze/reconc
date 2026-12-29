//go:build !windows

package challengerun

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The same inputs link once, other inputs never get the earlier program.
func TestLinkCache(t *testing.T) {
	// A tool wrapper of the caller would turn the cache off.
	t.Setenv("GOFLAGS", "")
	root := t.TempDir()
	home := filepath.Join(root, "a home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	cache := openLinks(home)
	p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": goAdd, "v_test.go": goTest("Total", "\tif Total(1, 2) != 3 {\n\t\tt.Fatal()\n\t}")})
	kept := func() int {
		entries, err := os.ReadDir(cache.directory)
		if err != nil {
			t.Fatal(err)
		}
		return len(entries) - 1
	}
	run := func(want string, programs int) {
		t.Helper()
		command := exec.Command("go", "test", "-count=1", "./...")
		command.Dir, command.Env = p.root, cache.use(os.Environ(), "go test ./...")
		output, err := command.CombinedOutput()
		if (err == nil) != (want == "ok") || !strings.Contains(string(output), want) || kept() != programs {
			t.Fatalf("%v, %d programs, want %d\n%s", err, kept(), programs, output)
		}
	}
	run("ok", 1)
	run("ok", 1)
	p.write(files{"v.go": goSubtract})
	run("FAIL", 2)
	p.write(files{"v.go": goAdd})
	run("ok", 2)
	// A broken entry must not become the program of a test.
	p.write(files{"v.go": "package v\n\nfunc Total(a, b int) int { return }\n"})
	run("build failed", 2)
	for _, environment := range [][]string{{"GOFLAGS=-toolexec=mine"}, nil} {
		command := map[bool]string{true: "go test ./...", false: "go test -toolexec=mine ./..."}[environment != nil]
		if got := strings.Join(cache.use(environment, command), " "); strings.Contains(got, "tool.sh") {
			t.Errorf("the wrapper of the user is gone: %s", got)
		}
	}
}
