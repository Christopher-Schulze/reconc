package hooks

const hookWorkerClientSource = `const killReconcProcessTree = (proc) => {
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
  const closing = new AbortController()

  const stoppedResult = (stderr, state) => (
    { code: 1, stdout: "", stderr, timedOut: false, aborted: false, truncated: false, invalidUTF8: false, ...state }
  )

  const workerError = (kind, message) => Object.assign(new Error(message), { reconcWorkerKind: kind })

  const boundedWorkerText = (value, limit) => {
    const bytes = new TextEncoder().encode(String(value))
    let end = Math.min(bytes.length, Math.max(0, limit))
    while (end > 0) {
      try { return new TextDecoder("utf-8", { fatal: true }).decode(bytes.slice(0, end)) } catch { end-- }
    }
    return ""
  }

  const abortWorker = (current) => {
    if (!current) return
    try { current.process.stdin.end() } catch {}
    killReconcProcessTree(current.process)
    try { current.reader.cancel() } catch {}
  }

  const killWorker = () => {
    const current = worker
    worker = undefined
    abortWorker(current)
  }

  const drainWorkerStderr = async (stream) => {
    try {
      const reader = stream.getReader()
      const chunks = []
      let remaining = 8192
      while (true) {
        const result = await reader.read()
        if (result.done) break
        const bytes = result.value instanceof Uint8Array ? result.value : new Uint8Array(result.value)
        const keep = Math.min(remaining, bytes.length)
        if (keep > 0) chunks.push(bytes.slice(0, keep))
        remaining -= keep
      }
      if (chunks.length > 0) {
        const size = chunks.reduce((total, chunk) => total + chunk.length, 0)
        const joined = new Uint8Array(size)
        let offset = 0
        for (const chunk of chunks) {
          joined.set(chunk, offset)
          offset += chunk.length
        }
        let diagnostic = "Reconc worker emitted invalid UTF-8 diagnostics"
        try { diagnostic = new TextDecoder("utf-8", { fatal: true }).decode(joined).trim() } catch {}
        if (diagnostic) console.error("reconc hook worker: " + diagnostic)
      }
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
      const bytes = next.value instanceof Uint8Array ? next.value : new Uint8Array(next.value)
      if (current.length + bytes.length > maxWorkerResponseBytes) {
        throw workerError("protocol", "Reconc worker response exceeded its frame limit")
      }
      if (!appendReconcWorkerBytes(current, bytes, maxWorkerResponseBytes)) {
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
    current.process.stdin.write(JSON.stringify(frame) + "\n")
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

  const execute = async (event, payload, signal, budget, deadline) => {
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
        stderr: boundedWorkerText(stderr, budget.maxOutputBytes),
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
      const reason = boundedWorkerText(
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
    serial = turn.then(() => undefined, () => undefined)
    return Promise.race([left, turn])
  }

  // Ends the worker process; the next call starts another one. It takes its turn
  // in the queue, so a call that arrives meanwhile waits for the new worker.
  const suspend = () => {
    const ended = serial.then(endWorker)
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
      serial.then(() => true),
      new Promise((resolve) => { timer = setTimeout(() => resolve(false), 1000) }),
    ])
    clearTimeout(timer)
    if (!drained) closing.abort()
    await suspend()
  }

  return { run, suspend, close, isClosed: () => closed }
}
`
