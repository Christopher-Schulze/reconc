//go:build !windows

package gitexec

import (
	"bytes"
	"context"
	"os/exec"
	"testing"
	"time"
)

// A process that another part of Reconc starts at the same moment holds the
// output of a finished Git until it runs its own program. That is no failure.
func TestOutputHeldForAMomentIsStillComplete(t *testing.T) {
	command := exec.CommandContext(context.Background(), "sh", "-c", "sleep 0.7 & printf complete")
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	configureGitCommand(command)
	started := time.Now()
	if err := command.Run(); err != nil || output.String() != "complete" {
		t.Fatalf("output = %q, err = %v", output.String(), err)
	}
	if took := time.Since(started); took > 10*time.Second {
		t.Fatalf("the finished command was waited for %s", took)
	}
}
