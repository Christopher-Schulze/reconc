//go:build windows

package runtime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// guardScriptProcess puts the script in a job that ends with this process. A
// release first lifts the limit, so background work of a finished script stays.
func guardScriptProcess(cmd *exec.Cmd) (protect func() error, release func() error) {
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
			// The script already ended.
			return nil
		}
		return errors.Join(windows.AssignProcessToJobObject(job, process), windows.CloseHandle(process))
	}, release
}

func configureScriptProcess(cmd *exec.Cmd, killGrace time.Duration) {
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		return cmd.Process.Kill()
	}
	cmd.WaitDelay = killGrace
}

func monitorScriptProcess(context.Context, int, <-chan struct{}, time.Duration) <-chan error {
	finished := make(chan error)
	close(finished)
	return finished
}
