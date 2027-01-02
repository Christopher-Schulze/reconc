// Package processgroup runs and signals process groups that Reconc owns.
package processgroup

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"
)

// outputWait is the least time an ended command gets until its output is closed.
// A process that starts at the same moment holds that output for a while on a
// busy machine, which is no failure of the command. A command can ask for more with its
// WaitDelay.
const outputWait = 2 * time.Second

// RunOwned runs a command created with exec.CommandContext(ctx, ...). When ctx
// ends or this process dies, the whole group ends with it. runErr is the
// result of the command, cleanupErr a failure to control the group.
func RunOwned(ctx context.Context, command *exec.Cmd, killGrace time.Duration) (runErr, cleanupErr error) {
	configureOwned(command, killGrace)
	protect, release := guardOwned(command)
	if runErr = command.Start(); runErr != nil {
		return runErr, release()
	}
	protectErr := protect()
	done := make(chan struct{})
	monitorFinished := monitorOwned(ctx, command.Process.Pid, done, killGrace)
	runErr = command.Wait()
	close(done)
	if err := <-monitorFinished; err != nil {
		cleanupErr = fmt.Errorf("clean process group: %w", err)
	}
	return runErr, errors.Join(cleanupErr, protectErr, release())
}
