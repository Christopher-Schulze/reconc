//go:build !windows

package processgroup

import (
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func group(t *testing.T) *exec.Cmd {
	t.Helper()
	command := exec.Command("/bin/sleep", "60")
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = End(command.Process.Pid) })
	return command
}

func ends(command *exec.Cmd, within time.Duration) bool {
	done := make(chan struct{})
	go func() { _ = command.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(within):
		return false
	}
}

// One watcher holds several groups. Only those that still run die with the
// owner.
func TestGuardEndsOnlyRunningGroups(t *testing.T) {
	var guard guard
	owner, err := guard.start()
	if err != nil {
		t.Fatal(err)
	}
	first, finished, last := group(t), group(t), group(t)
	for _, one := range []*exec.Cmd{first, finished, last} {
		if err := protectGroup(owner, one.Process.Pid); err != nil {
			t.Fatal(err)
		}
	}
	if err := forgetGroup(owner, finished.Process.Pid); err != nil {
		t.Fatal(err)
	}
	if again, err := guard.start(); err != nil || again != owner {
		t.Fatalf("a second watcher: %v", err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	if !ends(first, 20*time.Second) || !ends(last, 20*time.Second) {
		t.Error("a group outlived its owner")
	}
	if ends(finished, 300*time.Millisecond) {
		t.Error("the watcher ended a group that was released")
	}
	if err := guard.command.Wait(); err != nil {
		t.Error(err)
	}
}

func TestGuardStartsAgain(t *testing.T) {
	var guard guard
	owner, err := guard.start()
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if _, err := guard.command.Process.Wait(); err != nil {
		t.Fatal(err)
	}
	next, err := guard.start()
	if err != nil || next == owner {
		t.Fatalf("no new watcher: %v", err)
	}
	command := group(t)
	if err := protectGroup(next, command.Process.Pid); err != nil {
		t.Fatal(err)
	}
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
	if !ends(command, 20*time.Second) {
		t.Error("the group outlived its owner")
	}
	_ = guard.command.Wait()
}
