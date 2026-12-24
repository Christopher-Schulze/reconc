//go:build !windows

package cli

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// awaitHookWorkerFrame waits until the host sends more or closes the pipe. It
// reads nothing, so a replacing release finds the whole frame.
func awaitHookWorkerFrame() {
	input := []unix.PollFd{{Fd: 0, Events: unix.POLLIN}}
	for {
		if _, err := unix.Poll(input, -1); !errors.Is(err, unix.EINTR) {
			return
		}
	}
}

func restartHookWorker(path string) {
	// Exec only returns when the new file cannot run.
	_ = syscall.Exec(path, os.Args, os.Environ())
}
