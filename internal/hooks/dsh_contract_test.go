package hooks

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Runs the shipped extension against a bounded protocol peer, never a DSH host.
// Real policy decisions are separately covered by internal/cli/dsh_e2e_test.go.
func TestDSHGeneratedCompositionContract(t *testing.T) {
	runDSHContract(t, "composition")
}

func TestDSHNativeDecisionResponseContract(t *testing.T) {
	runDSHContract(t, "decisions")
}

func TestDSHBoundedDiagnosticFindings(t *testing.T) {
	runDSHContract(t, "diagnostics")
	runDSHContract(t, "diagnostics-timer")
}

func TestDSHWorkerLifecycleAndResourceContracts(t *testing.T) {
	for _, mode := range []string{"restart", "crash", "cancel", "deadline", "shutdown", "priority", "bytes", "count", "json", "observations", "decision-limit", "session-cancel", "session-limit", "route-setup", "route-evaluation", "route-stop", "route-combined", "host-missing-binary", "host-slow-start", "host-stop-overlap"} {
		t.Run(mode, func(t *testing.T) { runDSHContract(t, mode) })
	}
}

func runDSHContract(t *testing.T, mode string) {
	t.Helper()
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("Bun is required for DSH adapter contracts: %v", err)
	}
	repo := t.TempDir()
	artifact, err := Generate(KindDSH)
	if err != nil {
		t.Fatal(err)
	}
	content := artifact.Content
	if mode == "diagnostics-timer" {
		content = strings.Replace(content, "const diagnosticWindowMilliseconds = 30000", "const diagnosticWindowMilliseconds = 50", 1)
		if content == artifact.Content {
			t.Fatal("diagnostic timer fixture did not find its window")
		}
	}
	if strings.HasPrefix(mode, "route-") {
		event, milliseconds := "", ""
		switch mode {
		case "route-setup":
			event, milliseconds = "dsh-session-start", "5000"
		case "route-evaluation", "route-combined":
			event, milliseconds = "dsh-pre-tool-use", "10000"
		case "route-stop":
			event, milliseconds = "dsh-stop", "30000"
		default:
			t.Fatalf("unknown route fixture %q", mode)
		}
		original := `"` + event + `":{"timeoutMilliseconds":` + milliseconds
		if strings.Count(content, original) != 1 {
			t.Fatalf("route fixture did not find exactly one budget for %s", event)
		}
		content = strings.Replace(content, original, `"`+event+`":{"timeoutMilliseconds":500`, 1)
	}
	if mode == "deadline" {
		content = strings.Replace(content, `"dsh-post-tool-use":{"timeoutMilliseconds":5000`, `"dsh-post-tool-use":{"timeoutMilliseconds":150`, 1)
		if content == artifact.Content {
			t.Fatal("deadline fixture did not find the generated budget")
		}
	}
	if mode == "bytes" {
		content = strings.Replace(content, "const maxQueuedBytes = 128 * 1024 * 1024", "const maxQueuedBytes = 64 * 1024", 1)
		content = strings.Replace(content, "const maxRequestBytes = 64 * 1024 * 1024 + 64 * 1024", "const maxRequestBytes = 32 * 1024", 1)
		if strings.Contains(content, "128 * 1024 * 1024") || strings.Contains(content, "64 * 1024 * 1024") {
			t.Fatal("byte fixture did not replace the generated budgets")
		}
	}
	wrapper := "#!/bin/sh\nexec \"$RECONC_DSH_TEST_BUN\" \"$RECONC_DSH_TEST_PEER\"\n"
	switch mode {
	case "host-missing-binary":
		// The real wrapper, started where no candidate exists.
		wrapper = strings.Replace(GenerateWrapper().Content, "set -eu\n", "set -eu\nPATH=/nonexistent HOME=/nonexistent\n", 1)
	case "host-slow-start":
		wrapper = strings.Replace(wrapper, "exec", "sleep 3\nexec", 1)
	}
	for path, content := range map[string]string{
		artifact.TargetPath: content + "\nexport { WorkerTransport, jsonBytes, DSHDiagnostics }\n",
		WrapperPath:         wrapper,
	} {
		target := filepath.Join(repo, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	driver, err := filepath.Abs("testdata/dsh-contract.mjs")
	if err != nil {
		t.Fatal(err)
	}
	peer, err := filepath.Abs("testdata/dsh-worker-peer.mjs")
	if err != nil {
		t.Fatal(err)
	}
	runBunContractDriver(t, []string{"RECONC_DSH_TEST_BUN=" + bun, "RECONC_DSH_TEST_PEER=" + peer, "RECONC_DSH_TEST_LOG=" + filepath.Join(repo, "worker.jsonl"), "RECONC_DSH_TEST_MODE=" + mode},
		bun, driver, filepath.Join(repo, filepath.FromSlash(artifact.TargetPath)), repo, mode)
	if mode == "observations" {
		body, err := os.ReadFile(filepath.Join(repo, "worker.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("DSH wire measurements (metadata only):\n%s", body)
	}
}
