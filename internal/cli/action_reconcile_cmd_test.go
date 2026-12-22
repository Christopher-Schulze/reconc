package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/actionstate"
	"reconc.dev/reconc/internal/retention"
)

func TestActionReconcileNeverTouchesStateOfARunningGateway(t *testing.T) {
	home := filepath.Join(t.TempDir(), "operator-home")
	repository := t.TempDir()
	run := func(args ...string) (string, error) {
		var stdout bytes.Buffer
		err := runAction(append([]string{"reconcile"}, args...), &stdout)
		return stdout.String(), err
	}
	if output, err := run(repository, "--reconc-home", home); err != nil || !strings.HasPrefix(output, "No open calls.") {
		t.Fatalf("reconcile without action state = %q, %v", output, err)
	}
	if _, err := os.Lstat(home); !os.IsNotExist(err) {
		t.Fatalf("reconcile without action state created the home: %v", err)
	}
	if err := runAction([]string{"key", "init", "--reconc-home", home}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	resolvedHome, err := actionstate.ResolveHome(home)
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(repository)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := actionstate.AcquireIdentityKey(context.Background(), resolvedHome)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if _, err := actionstate.OpenStore(actionstate.StoreOptions{Home: resolvedHome, Repository: root, KeyLease: lease}); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(retention.ProjectDir(resolvedHome, root), "action", "state.json")
	if err := os.WriteFile(state, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(repository, "--reconc-home", home); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("reconcile beside a running gateway = %v", err)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := run(repository, "--reconc-home", home); err == nil || !strings.Contains(err.Error(), "state") {
		t.Fatalf("reconcile of a malformed state = %v", err)
	}
	if _, err := run(repository, "--unknown"); err == nil {
		t.Fatal("unknown flag was accepted")
	}
}
