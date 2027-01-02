//go:build !windows

package processgroup

import (
	"context"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func configureOwned(cmd *exec.Cmd, killGrace time.Duration) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	// Cancel sends SIGTERM to the whole process group. A shell may spawn
	// grandchildren (for example go build -> compile); killing only the shell
	// leaves those children orphaned and can exhaust the host process table.
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		// From here on only the grace counts.
		cmd.WaitDelay = killGrace
		if err := Signal(cmd.Process.Pid, syscall.SIGTERM); err != nil {
			if err == syscall.ESRCH {
				return os.ErrProcessDone
			}
			return err
		}
		return nil
	}
	cmd.WaitDelay = max(cmd.WaitDelay, killGrace, outputWait)
}

const shellPath = "/bin/sh"

// announceScript names its own group to the guard and then becomes the shell
// that runs the text. An owner that dies right after the start therefore never
// leaves a group behind that the guard does not know.
const announceScript = `echo "+ $$" >&3; exec 3>&-; exec /bin/sh -c "$1"`

// guardOwned ends the command with this process, even when a host kills
// it. A command still runs if the watcher cannot start.
func guardOwned(cmd *exec.Cmd) (protect func() error, release func() error) {
	none := func() error { return nil }
	owner, err := watcher.start()
	if err != nil {
		return none, none
	}
	release = func() error {
		if cmd.Process == nil {
			return nil
		}
		return forgetGroup(owner, cmd.Process.Pid)
	}
	if cmd.Path == shellPath && len(cmd.Args) == 3 && cmd.Args[1] == "-c" && len(cmd.ExtraFiles) == 0 {
		cmd.Path = SmallShell()
		cmd.Args = []string{cmd.Path, "-c", announceScript, shellPath, cmd.Args[2]}
		cmd.ExtraFiles = []*os.File{owner}
		return none, release
	}
	return func() error { return protectGroup(owner, cmd.Process.Pid) }, release
}

func monitorOwned(ctx context.Context, pid int, done <-chan struct{}, killGrace time.Duration) <-chan error {
	finished := make(chan error, 1)
	go func() {
		defer close(finished)
		select {
		case <-ctx.Done():
			timer := time.NewTimer(killGrace)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-done:
			}
		case <-done:
			if ctx.Err() == nil {
				return
			}
		}
		// Wait can reap a TERM-sensitive leader while resistant descendants
		// have closed their inherited streams. They still own this group.
		if err := Signal(pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
			finished <- err
		}
	}()
	return finished
}

// ShellCommand runs text the way `reconc exec --shell` does.
func ShellCommand(ctx context.Context, text string) *exec.Cmd {
	return exec.CommandContext(ctx, shellPath, "-c", text)
}

// End kills what a finished command left running in its group.
func End(pid int) error {
	if err := Signal(pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
		return err
	}
	return nil
}
