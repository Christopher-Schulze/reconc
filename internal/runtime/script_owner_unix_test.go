//go:build !windows

package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const scriptOwnerRepo = "RECONC_TEST_SCRIPT_OWNER_REPO"

// TestKilledOwnerEndsItsScripts kills a process while it runs a policy script,
// as a host does with a hook that ran out of time.
func TestKilledOwnerEndsItsScripts(t *testing.T) {
	if repo := os.Getenv(scriptOwnerRepo); repo != "" {
		_, err := RunScript(repo, "slow.sh", nil, ScriptInput{}, 60, 1)
		t.Fatalf("the owner outlived its script: %v", err)
	}
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "slow.sh"), []byte("#!/bin/sh\nsleep 25 &\necho \"$$ $!\" > pids.tmp\nmv pids.tmp pids\nwait\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	owner := exec.Command(os.Args[0], "-test.run=^TestKilledOwnerEndsItsScripts$")
	owner.Env = append(os.Environ(), scriptOwnerRepo+"="+repo)
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	var pids []int
	for deadline := time.Now().Add(20 * time.Second); len(pids) != 2; time.Sleep(10 * time.Millisecond) {
		if data, err := os.ReadFile(filepath.Join(repo, "pids")); err == nil {
			for _, field := range strings.Fields(string(data)) {
				pid, err := strconv.Atoi(field)
				if err != nil {
					t.Fatal(err)
				}
				pids = append(pids, pid)
			}
		} else if time.Now().After(deadline) {
			t.Fatal("the script did not start")
		}
	}
	if err := owner.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := owner.Wait(); err == nil {
		t.Fatal("the owner was not killed")
	}
	deadline := time.Now().Add(2 * time.Second)
	for _, pid := range pids {
		for syscall.Kill(pid, 0) == nil {
			if time.Now().After(deadline) {
				t.Fatalf("script process %d outlived its owner", pid)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestFinishedScriptKeepsItsBackgroundWork(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "done.sh"), []byte("#!/bin/sh\nsleep 20 >/dev/null 2>&1 &\necho $! > pid\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if outcome, err := RunScript(repo, "done.sh", nil, ScriptInput{}, 10, 1); err != nil || outcome.Status != "pass" {
		t.Fatalf("script = %+v, %v", outcome, err)
	}
	data, err := os.ReadFile(filepath.Join(repo, "pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("a finished script lost its background process: %v", err)
	}
}
