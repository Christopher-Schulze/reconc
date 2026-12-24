//go:build !windows

package cli

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const hookWorkerHelperEnv = "RECONC_TEST_HOOK_WORKER"

// Runs a real worker process when the test below starts this binary.
func TestHookWorkerHelperProcess(t *testing.T) {
	if os.Getenv(hookWorkerHelperEnv) == "" {
		t.Skip("only for the worker restart test")
	}
	if err := runHookWorker(nil, os.Stdin, os.Stdout); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

// A host keeps its worker for the whole session. After an upgrade the worker
// must continue as the new release instead of judging with the old one.
func TestHookWorkerContinuesAsTheReplacingRelease(t *testing.T) {
	directory := t.TempDir()
	binary := filepath.Join(directory, "reconc")
	source, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Link(source, binary); err != nil {
		t.Skipf("link the test binary: %v", err)
	}
	command := exec.Command(binary, "-test.run=^TestHookWorkerHelperProcess$")
	command.Env = append(os.Environ(), hookWorkerHelperEnv+"=1")
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	expire := time.AfterFunc(30*time.Second, func() { _ = command.Process.Kill() })
	defer expire.Stop()
	defer func() {
		_ = stdin.Close()
		_ = command.Wait()
	}()
	lines := bufio.NewReader(stdout)
	ask := func(id string) string {
		t.Helper()
		if _, err := io.WriteString(stdin, `{"format_version":1,"type":"ping","id":"`+id+`"}`+"\n"); err != nil {
			t.Fatal(err)
		}
		line, err := lines.ReadString('\n')
		if err != nil {
			t.Fatalf("read the answer to %s: %v", id, err)
		}
		return line
	}
	if line := ask("before"); !strings.Contains(line, `"id":"before"`) {
		t.Fatalf("first answer = %s", line)
	}
	replacement := filepath.Join(directory, "next")
	if err := os.WriteFile(replacement, []byte("#!/bin/sh\nwhile read -r line; do echo \"new release: $line\"; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, binary); err != nil {
		t.Fatal(err)
	}
	// The call that was already on its way still belongs to the old release.
	if line := ask("during"); !strings.Contains(line, `"id":"during"`) {
		t.Fatalf("answer during the upgrade = %s", line)
	}
	if line := ask("after"); !strings.HasPrefix(line, "new release: ") {
		t.Fatalf("the worker kept serving as the old release: %s", line)
	}
}
