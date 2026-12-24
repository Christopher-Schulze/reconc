package hooks

// hookProcessSource gives the adapters the Bun calls they use on hosts that run
// on Node.js. Pi is a Node.js program unless its compiled binary is installed.
const hookProcessSource = `import { spawn as spawnNodeProcess, spawnSync as spawnNodeProcessSync } from "node:child_process"
import { statSync } from "node:fs"
import { Readable } from "node:stream"

const Bun = globalThis.Bun ?? {
  file: (path) => ({ exists: async () => statSync(path, { throwIfNoEntry: false })?.isFile() === true }),
  spawnSync: (command, options) => spawnNodeProcessSync(command[0], command.slice(1), { stdio: "ignore", ...options }),
  spawn: (command, options) => {
    const child = spawnNodeProcess(command[0], command.slice(1), { cwd: options.cwd, stdio: ["pipe", "pipe", "pipe"], windowsHide: true })
    const exited = new Promise((resolve, reject) => {
      child.once("error", reject)
      child.once("exit", (code) => resolve(code ?? 137))
    })
    exited.catch(() => {})
    child.stdin.on("error", () => {})
    if (options.stdin !== "pipe") child.stdin.end(options.stdin)
    return {
      pid: child.pid,
      get exitCode() { return child.exitCode },
      get signalCode() { return child.signalCode },
      exited,
      stdin: child.stdin,
      stdout: Readable.toWeb(child.stdout),
      stderr: Readable.toWeb(child.stderr),
      kill: (signal) => child.kill(signal),
    }
  },
}
`

const hookWorkerClientSource = `const boundedText = (value, limit) => {
  const bytes = new TextEncoder().encode(String(value))
  let end = Math.min(bytes.length, Math.max(0, limit))
  while (end > 0) {
    try { return new TextDecoder("utf-8", { fatal: true }).decode(bytes.slice(0, end)) } catch { end-- }
  }
  return ""
}

const killReconcProcessTree = (proc) => {
  if (process.platform === "win32" && Number.isSafeInteger(proc?.pid) && proc.pid > 0) {
    try {
      Bun.spawnSync(["taskkill", "/PID", String(proc.pid), "/T", "/F"], {
        stdout: "ignore",
        stderr: "ignore",
      })
    } catch {}
  }
  try { proc.kill("SIGKILL") } catch {}
}

const appendReconcWorkerBytes = (current, right, maxBytes) => {
  const required = current.length + right.length
  if (required > maxBytes) return false
  if (required > current.capacity) {
    const capacity = Math.min(
      maxBytes,
      Math.max(required, Math.max(1024, current.capacity * 2)),
    )
    const grown = new Uint8Array(capacity)
    grown.set(current.buffer.subarray(0, current.length))
    current.buffer = grown
    current.capacity = capacity
  }
  current.buffer.set(right, current.length)
  current.length = required
  return true
}

const createReconcWorkerTransport = (repo, commandFor, runOneShot, canceledMessage, options = {}) => {
  const workerProtocolVersion = 1
  const maxWorkerResponseBytes = 128 * 1024
  const defaultStartupBackoffMilliseconds = [100, 500, 2500]
  const configuredStartupBackoff = Array.isArray(options.startupBackoffMilliseconds)
    ? options.startupBackoffMilliseconds.filter((value) => Number.isSafeInteger(value) && value > 0).slice(0, 8)
    : []
  const startupBackoffMilliseconds = configuredStartupBackoff.length > 0
    ? configuredStartupBackoff
    : defaultStartupBackoffMilliseconds
  const nowMilliseconds = typeof options.nowMilliseconds === "function"
    ? options.nowMilliseconds
    : () => globalThis.performance?.now?.() ?? Date.now()
  let worker = undefined
  let workerProtocolUnsupported = false
  let startupFailures = 0
  let startupRetryAt = 0
  let nextRequestID = 0
  let serial = Promise.resolve()
  let closed = false
  let stopGate = undefined
  const closing = new AbortController()

  const stoppedResult = (stderr, state) => (
    { code: 1, stdout: "", stderr, timedOut: false, aborted: false, truncated: false, invalidUTF8: false, ...state }
  )

  const workerError = (kind, message) => Object.assign(new Error(message), { reconcWorkerKind: kind })

  // A pipe reports the end of its worker later, after the call was answered.
  const ignoreRejection = (pending) => { Promise.resolve(pending).catch(() => {}) }

  const abortWorker = (current) => {
    if (!current) return
    try { ignoreRejection(current.process.stdin.end()) } catch {}
    killReconcProcessTree(current.process)
    try { ignoreRejection(current.reader.cancel()) } catch {}
  }

  // The system or a person may end an idle worker. No event is lost with it.
  const workerEnded = () => worker?.process.exitCode != null || worker?.process.signalCode != null

  const killWorker = () => {
    const current = worker
    worker = undefined
    abortWorker(current)
  }

  const drainWorkerStderr = async (stream) => {
    try {
      const reader = stream.getReader()
      const decoder = new TextDecoder()
      let diagnostic = ""
      while (true) {
        const { done, value } = await reader.read()
        if (done) break
        diagnostic = (diagnostic + decoder.decode(value, { stream: true })).slice(0, 8192)
      }
      if (diagnostic.trim()) console.error("reconc hook worker: " + diagnostic.trim())
    } catch {}
  }

  const readWorkerLine = async (current) => {
    while (true) {
      const newline = current.buffer.subarray(0, current.length).indexOf(10)
      if (newline >= 0) {
        let line = current.buffer.slice(0, newline)
        const remainder = current.buffer.slice(newline + 1, current.length)
        current.buffer = remainder
        current.length = remainder.length
        current.capacity = remainder.length
        if (line.length > 0 && line[line.length - 1] === 13) line = line.slice(0, -1)
        if (line.length === 0) throw workerError("protocol", "Reconc worker returned an empty frame")
        try {
          return new TextDecoder("utf-8", { fatal: true }).decode(line)
        } catch {
          throw workerError("protocol", "Reconc worker returned invalid UTF-8")
        }
      }
      const next = await current.reader.read()
      if (next.done) throw workerError("crash", "Reconc worker closed stdout")
      if (!appendReconcWorkerBytes(current, next.value, maxWorkerResponseBytes)) {
        throw workerError("protocol", "Reconc worker response exceeded its frame limit")
      }
    }
  }

  const waitForWorkerLine = async (current, timeoutMilliseconds, signal, timeoutKind) => {
    if (signal?.aborted) throw workerError("aborted", canceledMessage)
    let timeoutID
    let abort
    const stopped = new Promise((_, reject) => {
      timeoutID = setTimeout(() => reject(workerError(timeoutKind, "Reconc worker timed out")), Math.max(1, timeoutMilliseconds))
      abort = () => reject(workerError("aborted", canceledMessage))
      signal?.addEventListener("abort", abort, { once: true })
    })
    try {
      return await Promise.race([readWorkerLine(current), stopped])
    } finally {
      clearTimeout(timeoutID)
      signal?.removeEventListener("abort", abort)
    }
  }

  const writeWorkerFrame = (current, frame) => {
    ignoreRejection(current.process.stdin.write(JSON.stringify(frame) + "\n"))
  }

  const parseWorkerResponse = (text, id, expectedType) => {
    let response
    try { response = JSON.parse(text) } catch { throw workerError("protocol", "Reconc worker returned invalid JSON") }
    if (!response || typeof response !== "object" || Array.isArray(response)) {
      throw workerError("protocol", "Reconc worker response is not an object")
    }
    const allowed = new Set(["format_version", "type", "id", "code", "stdout", "stderr", "error"])
    if (Object.keys(response).some((key) => !allowed.has(key)) ||
        response.format_version !== workerProtocolVersion || response.type !== expectedType || response.id !== id ||
        !Number.isSafeInteger(response.code) || response.code < 0 || response.code > 255 ||
        (response.stdout !== undefined && typeof response.stdout !== "string") ||
        (response.stderr !== undefined && typeof response.stderr !== "string") ||
        (response.error !== undefined && typeof response.error !== "string")) {
      throw workerError("protocol", "Reconc worker response contract drifted")
    }
    return response
  }

  const startWorker = async (signal, budgetMilliseconds) => {
    if (workerEnded()) killWorker()
    if (worker) return worker
    if (workerProtocolUnsupported) throw workerError("unsupported", "Reconc worker protocol is unavailable")
    if (nowMilliseconds() < startupRetryAt) {
      throw workerError("backoff", "Reconc worker startup is cooling down after a transient failure")
    }
    let process
    let current
    try {
      const command = await commandFor("__worker_v1__")
      process = Bun.spawn(command, {
        cwd: repo,
        stdin: "pipe",
        stdout: "pipe",
        stderr: "pipe",
        killSignal: "SIGKILL",
      })
      current = { process, reader: process.stdout.getReader(), buffer: new Uint8Array(), length: 0, capacity: 0 }
      void drainWorkerStderr(process.stderr)
      const id = "ping-" + (++nextRequestID)
      writeWorkerFrame(current, { format_version: workerProtocolVersion, type: "ping", id })
      const startupBudget = Math.min(budgetMilliseconds, 2500, Math.max(500, Math.floor(budgetMilliseconds / 2)))
      const response = parseWorkerResponse(
        await waitForWorkerLine(current, startupBudget, signal, "startup"),
        id,
        "response",
      )
      if (response.code !== 0 || response.stdout || response.stderr || response.error) {
        throw workerError("protocol", "Reconc worker handshake was not clean")
      }
      worker = current
      startupFailures = 0
      startupRetryAt = 0
      return current
    } catch (error) {
      if (current) abortWorker(current)
      else if (process) killReconcProcessTree(process)
      if (error?.reconcWorkerKind === "protocol") {
        workerProtocolUnsupported = true
      } else if (error?.reconcWorkerKind !== "aborted" && error?.reconcWorkerKind !== "backoff") {
        const index = Math.min(startupFailures, startupBackoffMilliseconds.length - 1)
        startupFailures = Math.min(startupFailures + 1, startupBackoffMilliseconds.length)
        startupRetryAt = nowMilliseconds() + startupBackoffMilliseconds[index]
      }
      throw error
    }
  }

  // A Stop gate may run policy scripts for many seconds. The calls of other
  // sessions do not wait for it: meanwhile each one gets its own process.
  const isStopGate = (event) => /-(stop|before-settle)$/.test(event)
  const execute = (event, payload, signal, budget, deadline) => {
    if (stopGate) return runOneShot(event, payload, signal, Math.max(1, deadline - Date.now()))
    const result = askWorker(event, payload, signal, budget, deadline)
    if (isStopGate(event)) stopGate = result.finally(() => { stopGate = undefined })
    return result
  }

  const askWorker = async (event, payload, signal, budget, deadline) => {
    if (signal?.aborted) return stoppedResult(canceledMessage, { aborted: true })
    if (workerProtocolUnsupported || nowMilliseconds() < startupRetryAt) {
      return runOneShot(event, payload, signal, Math.max(1, deadline - Date.now()))
    }
    let current
    try {
      current = await startWorker(signal, deadline - Date.now())
    } catch (error) {
      if (error?.reconcWorkerKind === "aborted") {
        return stoppedResult(canceledMessage, { aborted: true })
      }
      const remaining = deadline - Date.now()
      if (remaining <= 0) {
        return stoppedResult("Reconc worker startup timed out", { timedOut: true })
      }
      return runOneShot(event, payload, signal, remaining)
    }
    const id = "request-" + (++nextRequestID)
    try {
      writeWorkerFrame(current, {
        format_version: workerProtocolVersion,
        type: "request",
        id,
        event,
        repo,
        payload,
      })
      const remaining = deadline - Date.now()
      if (remaining <= 0) throw workerError("timeout", "Reconc worker request timed out")
      const response = parseWorkerResponse(
        await waitForWorkerLine(current, remaining, signal, "timeout"),
        id,
        "response",
      )
      const acknowledgedError = response.error || ""
      const stderr = [response.stderr || "", acknowledgedError].filter(Boolean).join("\n")
      return {
        code: acknowledgedError && response.code === 0 ? 1 : response.code,
        stdout: response.stdout || "",
        stderr: boundedText(stderr, budget.maxOutputBytes),
        timedOut: false,
        aborted: false,
        truncated: false,
        invalidUTF8: false,
      }
    } catch (error) {
      killWorker()
      if (error?.reconcWorkerKind === "aborted") {
        return stoppedResult(canceledMessage, { aborted: true })
      }
      if (error?.reconcWorkerKind === "timeout") {
        return stoppedResult("Reconc worker request timed out", { timedOut: true })
      }
      if (error?.reconcWorkerKind === "protocol") workerProtocolUnsupported = true
      const reason = boundedText(
        "Reconc worker delivery was ambiguous; the event was not replayed: " + (error?.message || error),
        budget.maxOutputBytes,
      )
      return stoppedResult(reason)
    }
  }

  // One deadline covers the wait and the work. A call that is canceled or
  // expires while it waits leaves the queue at once.
  const run = (event, payload, hostSignal) => {
    if (closed) return Promise.resolve(stoppedResult("The Reconc hook worker is closed", { aborted: true }))
    if (hostSignal?.aborted) return Promise.resolve(stoppedResult(canceledMessage, { aborted: true }))
    const budget = routeBudgets[event] || { timeoutMilliseconds: 5000, maxOutputBytes: 8192 }
    const deadline = Date.now() + budget.timeoutMilliseconds
    const signal = hostSignal ? AbortSignal.any([hostSignal, closing.signal]) : closing.signal
    let waiting = true
    let leave
    const left = new Promise((resolve) => { leave = resolve })
    const stopWaiting = (result) => {
      if (!waiting) return
      waiting = false
      clearTimeout(timer)
      signal.removeEventListener("abort", cancel)
      if (result) leave(result)
    }
    const cancel = () => stopWaiting(stoppedResult(canceledMessage, { aborted: true }))
    const timer = setTimeout(
      () => stopWaiting(stoppedResult("Reconc hook timed out in the queue", { timedOut: true })),
      budget.timeoutMilliseconds,
    )
    signal.addEventListener("abort", cancel, { once: true })
    const turn = serial.then(() => {
      if (!waiting) return left
      stopWaiting()
      return execute(event, payload, signal, budget, deadline)
    })
    serial = (isStopGate(event) ? serial : turn).then(() => undefined, () => undefined)
    return Promise.race([left, turn])
  }

  // Ends the worker process; the next call starts another one. It takes its turn
  // in the queue, so a call that arrives meanwhile waits for the new worker.
  const suspend = () => {
    const ended = serial.then(() => (stopGate ? undefined : endWorker()))
    serial = ended
    return ended
  }
  const endWorker = async () => {
    const current = worker
    if (!current) return
    const id = "shutdown-" + (++nextRequestID)
    try {
      writeWorkerFrame(current, { format_version: workerProtocolVersion, type: "shutdown", id })
      parseWorkerResponse(await waitForWorkerLine(current, 200, undefined, "shutdown"), id, "shutdown")
    } catch {}
    killWorker()
  }

  // Rejects new calls, gives queued ones one second, then ends everything.
  const close = async () => {
    if (closed) return
    closed = true
    let timer
    const drained = await Promise.race([
      serial.then(() => stopGate).then(() => true),
      new Promise((resolve) => { timer = setTimeout(() => resolve(false), 1000) }),
    ])
    clearTimeout(timer)
    if (!drained) closing.abort()
    await stopGate
    await suspend()
  }

  return { run, suspend, close, isClosed: () => closed }
}
`

// hookOneShotSource runs one hook process per call: before the worker is ready,
// beside a Stop gate, and wherever the worker protocol is unavailable.
const hookOneShotSource = `
const reconcCommand = async (repo, event) => {
  const wrapper = repo + "/tools/reconc/bin/hook"
  if (await Bun.file(wrapper).exists()) {
    if (process.platform === "win32") return ["sh", wrapper, event, repo]
    return [wrapper, event, repo]
  }
  let binary = "reconc"
  for (const local of [repo + "/reconc", repo + "/.build/bin/reconc"]) {
    if (await Bun.file(local).exists()) binary = local
  }
  if (event === "__worker_v1__") return [binary, "hook", "worker"]
  return [binary, "hook", "runtime", event, repo]
}

// Both output streams share one byte budget.
const readCombined = async (stdout, stderr, limit, signal) => {
  const marker = new TextEncoder().encode("\n[reconc output truncated]")
  let remaining = Math.max(0, limit)
  let truncated = false
  const drain = async (stream) => {
    const chunks = []
    const reader = stream.getReader()
    const stopped = new Promise((resolve) => {
      signal.addEventListener("abort", () => { reader.cancel().catch(() => {}); resolve({ done: true }) }, { once: true })
    })
    while (true) {
      const { done, value } = await Promise.race([reader.read(), stopped])
      if (done) break
      const keep = Math.min(remaining, value.length)
      if (keep > 0) chunks.push(value.slice(0, keep))
      remaining -= keep
      if (keep < value.length) truncated = true
    }
    const joined = new Uint8Array(chunks.reduce((total, chunk) => total + chunk.length, 0))
    let offset = 0
    for (const chunk of chunks) {
      joined.set(chunk, offset)
      offset += chunk.length
    }
    return joined
  }
  const [stdoutBytes, stderrBytes] = await Promise.all([drain(stdout), drain(stderr)])
  let stdoutKeep = stdoutBytes.length
  let stderrKeep = stderrBytes.length
  const marked = truncated && limit >= marker.length
  if (marked) {
    const removeFromStderr = Math.min(stderrKeep, marker.length)
    stderrKeep -= removeFromStderr
    stdoutKeep -= Math.min(stdoutKeep, marker.length - removeFromStderr)
  }
  const decode = (bytes, end) => new TextDecoder("utf-8", { fatal: true }).decode(bytes.slice(0, end))
  try {
    const suffix = marked ? decode(marker, marker.length) : ""
    return { stdout: decode(stdoutBytes, stdoutKeep).trim(), stderr: (decode(stderrBytes, stderrKeep) + suffix).trim(), truncated, invalidUTF8: false }
  } catch {
    return { stdout: "", stderr: boundedText("[reconc invalid UTF-8 output]", limit), truncated, invalidUTF8: true }
  }
}

const runReconcOnce = async (repo, event, payload, signal, timeoutMilliseconds, canceledMessage) => {
  const budget = routeBudgets[event] ?? { maxOutputBytes: 8192 }
  const result = { code: 1, stdout: "", stderr: "", timedOut: false, aborted: signal.aborted, truncated: false, invalidUTF8: false }
  const outputAbort = new AbortController()
  let proc
  const stop = () => {
    outputAbort.abort()
    if (proc) killReconcProcessTree(proc)
  }
  const abort = () => {
    result.aborted = true
    stop()
  }
  signal.addEventListener("abort", abort, { once: true })
  const timer = setTimeout(() => {
    result.timedOut = true
    stop()
  }, timeoutMilliseconds)
  try {
    const command = await reconcCommand(repo, event)
    if (outputAbort.signal.aborted || signal.aborted) return { ...result, stderr: canceledMessage }
    // A hook that exits without reading its payload keeps its own result.
    proc = Bun.spawn(command, {
      cwd: repo, stdin: new TextEncoder().encode(JSON.stringify(payload)), stdout: "pipe", stderr: "pipe", killSignal: "SIGKILL",
    })
    const [code, output] = await Promise.all([proc.exited, readCombined(proc.stdout, proc.stderr, budget.maxOutputBytes, outputAbort.signal)])
    return { ...result, code, ...output }
  } catch (error) {
    stop()
    return { ...result, stderr: boundedText(error, budget.maxOutputBytes) }
  } finally {
    clearTimeout(timer)
    signal.removeEventListener("abort", abort)
  }
}

const createReconcHookClient = (repo, canceledMessage) => createReconcWorkerTransport(
  repo,
  (event) => reconcCommand(repo, event),
  (event, payload, signal, timeoutMilliseconds) => runReconcOnce(repo, event, payload, signal, timeoutMilliseconds, canceledMessage),
  canceledMessage,
)
`

// hookClientSource is everything the adapters for Bun and Node.js hosts share.
const hookClientSource = hookProcessSource + "\n" + hookWorkerClientSource + hookOneShotSource
