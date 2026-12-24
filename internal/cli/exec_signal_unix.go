//go:build !windows

package cli

import (
	"os"
	"syscall"
)

// execSignals end a command that runs under `reconc exec`.
var execSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}
