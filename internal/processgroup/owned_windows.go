//go:build windows

package processgroup

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// guardOwned puts the command in a job that ends with this process. A
// release first lifts the limit, so background work of a finished command stays.
func guardOwned(cmd *exec.Cmd) (protect func() error, release func() error) {
	none := func() error { return nil }
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return none, none
	}
	setLimits := func(flags uint32) error {
		limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
		limits.BasicLimitInformation.LimitFlags = flags
		_, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
		return err
	}
	release = func() error { return errors.Join(setLimits(0), windows.CloseHandle(job)) }
	if setLimits(windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE) != nil {
		return none, release
	}
	return func() error {
		process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
		if err != nil {
			// The command already ended.
			return nil
		}
		return errors.Join(windows.AssignProcessToJobObject(job, process), windows.CloseHandle(process))
	}, release
}

func configureOwned(cmd *exec.Cmd, killGrace time.Duration) {
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		// From here on only the grace counts.
		cmd.WaitDelay = killGrace
		return cmd.Process.Kill()
	}
	cmd.WaitDelay = max(cmd.WaitDelay, killGrace, outputWait)
}

func monitorOwned(context.Context, int, <-chan struct{}, time.Duration) <-chan error {
	finished := make(chan error)
	close(finished)
	return finished
}

// ShellCommand runs text the way `reconc exec --shell` does.
func ShellCommand(ctx context.Context, text string) *exec.Cmd {
	return exec.CommandContext(ctx, "cmd.exe", "/S", "/C", text)
}

// End has nothing to do: Windows has no process groups to signal.
func End(int) error { return nil }

// SmallShell is the shell of a Unix system, if one is installed.
func SmallShell() string { return "sh" }
