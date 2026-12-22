//go:build !windows

package processgroup

import (
	"os/exec"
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
