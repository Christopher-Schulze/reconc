package hooks

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Pi installs as a Node.js program, and Node.js has no Bun global.
func TestPersistentAdaptersRunOnNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skipf("Node.js is not installed: %v", err)
	}
	if _, err := exec.LookPath("bun"); err != nil {
		t.Fatalf("Bun is required to run the fake worker: %v", err)
	}
	for _, kind := range []string{KindOpenCode, KindKilo, KindOMP, KindPi} {
		t.Run(kind, func(t *testing.T) {
			repo, artifactPath, environment := workerContractRepo(t, kind, fakeWorkerWrapper, fakeBunHookWorker)
			// The adapter is an ES module whatever its host names the file.
			if filepath.Ext(artifactPath) == ".js" {
				module := strings.TrimSuffix(artifactPath, ".js") + ".mjs"
				if err := os.Rename(artifactPath, module); err != nil {
					t.Fatal(err)
				}
				artifactPath = module
			}
			driver := filepath.Join(repo, "driver.mjs")
			if err := os.WriteFile(driver, []byte(strings.ReplaceAll(persistentWorkerDriver, "Bun.argv", "process.argv")), 0o644); err != nil {
				t.Fatal(err)
			}
			command := exec.Command(node, driver, artifactPath, kind, repo)
			command.Env = append(os.Environ(), environment...)
			output, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("%s on Node.js: %v\n%s", kind, err, output)
			}
			requests := 0
			for _, record := range readWorkerTransportRecords(t, filepath.Join(repo, "worker-frames.jsonl")) {
				if record["record"] == "request" {
					requests++
				}
			}
			if requests < 3 {
				t.Fatalf("%s sent %d requests on Node.js\n%s", kind, requests, output)
			}
		})
	}
}

func workerContractRepo(t *testing.T, kind, wrapper, worker string) (string, string, []string) {
	t.Helper()
	repo := t.TempDir()
	artifact, err := Generate(kind)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(repo, "fake-worker.js")
	artifactPath := filepath.Join(repo, filepath.FromSlash(artifact.TargetPath))
	for path, content := range map[string]string{
		artifactPath: artifact.Content, program: worker,
		filepath.Join(repo, filepath.FromSlash(WrapperPath)): wrapper,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return repo, artifactPath, []string{
		"RECONC_WORKER_TEST_LOG=" + filepath.Join(repo, "worker-frames.jsonl"),
		"RECONC_WORKER_TEST_PROGRAM=" + program,
		"RECONC_WORKER_WRAPPER_LOG=" + filepath.Join(repo, "wrapper.log"),
	}
}

// The transport is driven directly, as in the queue contract.
func TestWorkerSurvivesIdleDeathStopGatesAndBrokenPipes(t *testing.T) {
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("Bun is required to verify the worker transport: %v", err)
	}
	directory := t.TempDir()
	worker := filepath.Join(directory, "worker.js")
	if err := os.WriteFile(worker, []byte(slowBunHookWorker), 0o644); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(directory, "driver.js")
	if err := os.WriteFile(driver, []byte(hookWorkerClientSource+workerResilienceDriver), 0o644); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(bun, driver, bun, worker).CombinedOutput(); err != nil {
		t.Fatalf("worker resilience contract: %v\n%s", err, output)
	}
}

const workerResilienceDriver = `
const routeBudgets = {
  "x-stop": { timeoutMilliseconds: 10000, maxOutputBytes: 8192 },
  tool: { timeoutMilliseconds: 1000, maxOutputBytes: 8192 },
}
const spawned = []
const originalSpawn = Bun.spawn
Bun.spawn = (...args) => { const child = originalSpawn(...args); spawned.push(child.pid); return child }
const aside = []
const oneShot = async (event) => { aside.push(event); return { code: 0, stdout: "aside", stderr: "", timedOut: false } }
const check = (ok, message, value) => { if (!ok) throw new Error(message + ": " + JSON.stringify(value)) }
const queue = createReconcWorkerTransport(process.cwd(), async () => [Bun.argv[2], Bun.argv[3]], oneShot, "canceled")

// A worker that ended while no call was open costs nobody a decision.
check((await queue.run("tool", { wait: 0 })).code === 0, "first call", null)
process.kill(spawned[0], "SIGKILL")
await Bun.sleep(200)
const revived = await queue.run("tool", { wait: 0 })
check(revived.code === 0 && spawned.length === 2 && aside.length === 0, "a call after an idle death failed", { revived, spawned, aside })

// The Stop gate of one session does not hold up the tool calls of another.
const stop = queue.run("x-stop", { wait: 2500 })
const started = Date.now()
const during = await Promise.all([queue.run("tool", { wait: 0 }), queue.run("tool", { wait: 0 })])
check(during.every((result) => result.stdout === "aside") && Date.now() - started < 800, "calls waited for a Stop gate", { during, elapsed: Date.now() - started })
await queue.suspend()
check((await stop).code === 0, "the Stop gate was disturbed", await stop)
check((await queue.run("tool", { wait: 0 })).stdout === "", "the worker was not used after the Stop gate", null)

// A pipe that breaks under a large request is not an unhandled rejection.
process.kill(spawned.at(-1), "SIGSTOP")
const broken = queue.run("tool", { wait: 0, content: "x".repeat(1 << 20) })
await Bun.sleep(100)
process.kill(spawned.at(-1), "SIGKILL")
check((await broken).code === 1, "a broken pipe passed as a decision", await broken)
await Bun.sleep(200)
await queue.close()
`
