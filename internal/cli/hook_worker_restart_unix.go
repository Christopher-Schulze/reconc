//go:build !windows

package cli

import (
	"os"
	"syscall"
)

func restartHookWorker(path string) {
	// Exec only returns when the new file cannot run.
	_ = syscall.Exec(path, os.Args, os.Environ())
}
