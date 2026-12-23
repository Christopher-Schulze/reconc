//go:build !windows

package processgroup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestConfigureOwnedUsesUnixProcessGroup(t *testing.T) {
	cmd := exec.Command("sh", "-c", "exit 0")
	configureOwned(cmd, 2*time.Second)

	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		t.Fatal("unix process must run in its own process group")
	}
	if cmd.Cancel == nil {
		t.Fatal("unix process must install process-group cancellation")
	}
	if cmd.WaitDelay != 2*time.Second {
		t.Fatalf("expected WaitDelay=2s, got %s", cmd.WaitDelay)
	}
}

func TestGuardKnowsAShellCommandBeforeItRuns(t *testing.T) {
	started := filepath.Join(t.TempDir(), "started")
	command := ShellCommand(context.Background(), "echo x > '"+started+"'; sleep 60")
	configureOwned(command, time.Second)
	_, release := guardOwned(command)
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- command.Wait() }()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("the command did not start")
		}
	}
	// The owner dies here, before it could name the group itself.
	if len(command.ExtraFiles) == 1 {
		if err := command.ExtraFiles[0].Close(); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-ended:
		if status, ok := command.ProcessState.Sys().(syscall.WaitStatus); !ok || status.Signal() != syscall.SIGKILL {
			t.Fatalf("the command ended with %v", command.ProcessState)
		}
	case <-time.After(20 * time.Second):
		if err := End(command.Process.Pid); err != nil {
			t.Error(err)
		}
		<-ended
		t.Error("the command outlived its owner")
	}
	// The owner's end of the pipe is closed already.
	_ = release()
	for deadline := time.Now().Add(5 * time.Second); Signal(command.Process.Pid, 0) == nil; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Error("a process of the group outlived its owner")
			if err := End(command.Process.Pid); err != nil {
				t.Error(err)
			}
			break
		}
	}
}

func TestAnnouncedShellCommandKeepsTextOutputAndExitCode(t *testing.T) {
	command := ShellCommand(context.Background(), `printf '%s|%s|%s' "$0" "$#" "a  b"; test "$(ps -o pgid= -p $$ | tr -d ' ')" = $$ || exit 9; (: >&3) 2>/dev/null && exit 8; exit 7`)
	output := &bytes.Buffer{}
	command.Stdout = output
	runErr, cleanupErr := RunOwned(context.Background(), command, time.Second)
	if cleanupErr != nil {
		t.Fatal(cleanupErr)
	}
	var exit *exec.ExitError
	if !errors.As(runErr, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("the command ended with %v", runErr)
	}
	if got, want := output.String(), "/bin/sh|0|a  b"; got != want {
		t.Fatalf("output %q, want %q", got, want)
	}
}
