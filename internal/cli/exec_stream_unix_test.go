//go:build !windows

package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"reconc.dev/reconc/internal/runtime/agentsession"
)

// execHelper runs `reconc exec` in its own process, as a signal or a stream of
// this test process would hit the test itself.
func execHelper(t *testing.T, repo string, command ...string) *exec.Cmd {
	t.Helper()
	helper := exec.Command(os.Args[0], append([]string{"-test.run=^TestExecHelperProcess$", cliTestChildFlag(), "--", "exec", repo, "--"}, command...)...)
	helper.Env = append(os.Environ(), "RECONC_EXEC_HELPER=1")
	return helper
}

func TestExecHelperProcess(t *testing.T) {
	if os.Getenv("RECONC_EXEC_HELPER") != "1" {
		t.Skip("runs only as a child")
	}
	for index, argument := range os.Args {
		if argument == "--" {
			os.Exit(ExitCode(Run(os.Args[index+1:], "test", os.Stdout, os.Stderr)))
		}
	}
}

func TestExecDoesNotWaitForWhatTheCommandLeavesInTheBackground(t *testing.T) {
	repo := makeCheckRepo(t, "rules: []\n")
	t.Setenv(agentsession.StateRootEnv, filepath.Join(t.TempDir(), "state"))
	output, err := os.Create(filepath.Join(t.TempDir(), "output"))
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	helper := execHelper(t, repo, "sh", "-c", "sleep 20 & echo started $!")
	helper.Stdout = output
	started := time.Now()
	if err := helper.Run(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took > 10*time.Second {
		t.Fatalf("exec waited %s for a background process", took)
	}
	text, err := os.ReadFile(output.Name())
	if err != nil || !strings.HasPrefix(string(text), "started ") {
		t.Fatalf("output = %q, err = %v", text, err)
	}
	_ = exec.Command("kill", strings.TrimSpace(strings.TrimPrefix(string(text), "started "))).Run()
}

func TestExecEndsItsCommandAndRecordsTheResultWhenItIsTerminated(t *testing.T) {
	repo := makeCheckRepo(t, "rules: []\n")
	t.Setenv(agentsession.StateRootEnv, filepath.Join(t.TempDir(), "state"))
	if _, err := startTestSession(repo, "exec-terminated"); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "running")
	helper := execHelper(t, repo, "sh", "-c", "trap 'rm "+marker+"; exit 7' TERM; : > "+marker+"; while :; do sleep 0.05; done")
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the command did not start")
		}
	}
	if err := helper.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_ = helper.Wait()
	if code := helper.ProcessState.ExitCode(); code != 7 {
		t.Fatalf("exit code = %d, want the 7 of the command", code)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the command survived: %v", err)
	}
	evidence, err := agentsession.ActiveEvidence(repo)
	if err != nil || len(evidence.CommandResults) != 1 || evidence.CommandResults[0].Outcome != "failure" {
		t.Fatalf("recorded %+v, err = %v", evidence.CommandResults, err)
	}
}

// nohup starts a command with SIGHUP ignored, so that it outlives the terminal.
func TestExecKeepsASignalIgnoredThatItInherits(t *testing.T) {
	repo := makeCheckRepo(t, "rules: []\n")
	t.Setenv(agentsession.StateRootEnv, filepath.Join(t.TempDir(), "state"))
	marker := filepath.Join(t.TempDir(), "running")
	inner := execHelper(t, repo, "sh", "-c", ": > "+marker+"; while [ -e "+marker+" ]; do sleep 0.05; done; exit 5")
	helper := exec.Command("sh", append([]string{"-c", `trap "" HUP; exec "$@"`, "sh"}, inner.Args...)...)
	helper.Env = inner.Env
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the command did not start")
		}
	}
	if err := helper.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	_ = helper.Wait()
	if code := helper.ProcessState.ExitCode(); code != 5 {
		t.Fatalf("exit code = %d (%s), want the 5 of the command", code, helper.ProcessState)
	}
}
