package hooks

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The transport is driven directly: its queue, deadline and close rules are the
// same for every adapter that embeds it.
func TestWorkerQueueDeadlineAbortAndClose(t *testing.T) {
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("Bun is required to verify the worker queue: %v", err)
	}
	directory := t.TempDir()
	worker := filepath.Join(directory, "worker.js")
	if err := os.WriteFile(worker, []byte(slowBunHookWorker), 0o644); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(directory, "driver.js")
	if err := os.WriteFile(driver, []byte(hookWorkerClientSource+workerQueueDriver), 0o644); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(bun, driver, bun, worker).CombinedOutput(); err != nil {
		t.Fatalf("worker queue contract: %v\n%s", err, output)
	}
}

const slowBunHookWorker = `
let buffered = ""
for await (const chunk of Bun.stdin.stream()) {
  buffered += new TextDecoder().decode(chunk)
  while (buffered.includes("\n")) {
    const frame = JSON.parse(buffered.slice(0, buffered.indexOf("\n")))
    buffered = buffered.slice(buffered.indexOf("\n") + 1)
    if (frame.type === "request") await Bun.sleep(frame.payload.wait)
    console.log(JSON.stringify({ format_version: 1, type: frame.type === "shutdown" ? "shutdown" : "response", id: frame.id, code: 0 }))
    if (frame.type === "shutdown") process.exit(0)
  }
}
`

const workerQueueDriver = `
const routeBudgets = {
  slow: { timeoutMilliseconds: 10000, maxOutputBytes: 8192 },
  quick: { timeoutMilliseconds: 1000, maxOutputBytes: 8192 },
}
const spawned = []
const originalSpawn = Bun.spawn
Bun.spawn = (...args) => { const child = originalSpawn(...args); spawned.push(child.pid); return child }
const alive = () => spawned.filter((pid) => { try { process.kill(pid, 0); return true } catch { return false } })
const oneShot = async () => { throw new Error("unexpected one-shot fallback") }
const transport = () => createReconcWorkerTransport(process.cwd(), async () => [Bun.argv[2], Bun.argv[3]], oneShot, "canceled")
const timed = async (promise) => { const start = Date.now(); const result = await promise; return { result, elapsed: Date.now() - start } }
const check = (ok, message, value) => { if (!ok) throw new Error(message + ": " + JSON.stringify(value)) }

const queue = transport()
await queue.run("slow", { wait: 0 })
const slow = queue.run("slow", { wait: 2500 })
const abort = new AbortController()
setTimeout(() => abort.abort(), 200)
const [expired, canceled] = await Promise.all([
  timed(queue.run("quick", { wait: 0 })),
  timed(queue.run("quick", { wait: 0 }, abort.signal)),
])
check(expired.result.timedOut && expired.elapsed <= 1200, "queued deadline", expired)
check(canceled.result.aborted && canceled.elapsed <= 400, "queued abort", canceled)
check((await slow).code === 0, "the running call was disturbed", await slow)
check((await queue.run("quick", { wait: 0 })).code === 0, "the queue stalled after departures", null)

await queue.suspend()
await Bun.sleep(200)
check(alive().length === 0, "suspend left a worker", alive())
check((await queue.run("quick", { wait: 0 })).code === 0, "suspend was permanent", null)

// A session that ends must not disturb the call of another one.
for (let round = 0; round < 10; round += 1) {
  const [, next] = await Promise.all([queue.suspend(), queue.run("quick", { wait: 0 })])
  check(next.code === 0, "suspend broke the next call", next)
}

const running = queue.run("slow", { wait: 9000 })
await Bun.sleep(100)
const closing = await timed(queue.close())
check(closing.elapsed < 1800, "close waited for a running call", closing)
check((await running).aborted, "close did not end the running call", await running)
const late = await queue.run("quick", { wait: 0 })
check(late.aborted && late.code === 1, "a closed transport accepted work", late)
await Bun.sleep(100)
check(alive().length === 0, "close left a worker", alive())
process.exit(0)
`
