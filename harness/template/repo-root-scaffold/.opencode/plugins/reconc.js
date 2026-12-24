// Managed by reconc. Project-local opencode policy adapter.
// Policy, session state, and continuation decisions stay in the Go runtime.

import { spawn as spawnNodeProcess, spawnSync as spawnNodeProcessSync } from "node:child_process"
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

const boundedText = (value, limit) => {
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

const fallbackSessionID = globalThis.crypto?.randomUUID?.() ?? "opencode-" + Date.now()
const startedSessions = new Set()
const startingSessions = new Map()
const terminalToolFailures = new Set()
const maxRememberedToolFailures = 1024
const routeBudgets = {"opencode-continuation-accepted":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow","maxContinuations":10},"opencode-continuation-failed":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow","maxContinuations":10},"opencode-continuation-suppressed":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow","maxContinuations":10},"opencode-continuation-unavailable":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow","maxContinuations":10},"opencode-permission-request":{"timeoutMilliseconds":10000,"maxOutputBytes":8192,"errorPolicy":"block","timeoutPolicy":"block"},"opencode-post-compaction":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"opencode-post-tool-use":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"opencode-post-tool-use-failure":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"opencode-pre-compaction":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"opencode-pre-tool-use":{"timeoutMilliseconds":10000,"maxOutputBytes":8192,"errorPolicy":"block","timeoutPolicy":"block"},"opencode-session-end":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"opencode-session-start":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"opencode-stop":{"timeoutMilliseconds":30000,"maxOutputBytes":8192,"errorPolicy":"block","timeoutPolicy":"allow","maxContinuations":10},"opencode-user-prompt-submit":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"}}
const continuationStates = new Map()
const maxContinuationSessions = 1024
let continuationTouch = 0
let capacityDiagnosticActive = false

const sessionIDFrom = (value, depth = 0) => {
  if (!value || depth > 6) return ""
  if (typeof value === "string") return value.startsWith("ses_") ? value : ""
  if (Array.isArray(value)) {
    for (const item of value) {
      const found = sessionIDFrom(item, depth + 1)
      if (found) return found
    }
    return ""
  }
  if (typeof value !== "object") return ""
  for (const key of ["sessionID", "sessionId", "session_id", "session"]) {
    const candidate = value[key]
    if (typeof candidate === "string" && candidate.trim() !== "") return candidate.trim()
    const found = sessionIDFrom(value[key], depth + 1)
    if (found) return found
  }
  for (const item of Object.values(value)) {
    const found = sessionIDFrom(item, depth + 1)
    if (found) return found
  }
  return ""
}

const normalizeTool = (tool) => {
  switch (String(tool || "").toLowerCase()) {
    case "read": return "Read"
    case "write": return "Write"
    case "edit": return "Edit"
    case "multiedit": return "MultiEdit"
    case "patch":
    case "apply_patch": return "apply_patch"
    case "bash":
    case "shell": return "Bash"
    default: return tool || ""
  }
}

const ReconcOpenCodeServer = async ({ directory, worktree, client }) => {
  const repo = (worktree !== "/" && worktree) || directory || process.cwd()
  const workerTransport = createReconcHookClient(repo, "Host canceled the Reconc hook")
  const run = (event, payload) => workerTransport.run(event, payload)

  // An observation cannot block the tool, so a lost one is told to the person
  // once per session and cause.
  const reportedLosses = new Set()
  const observe = async (event, payload) => {
    const result = await run(event, payload)
    const notice = result.stderr.split("\n").find((line) => line.startsWith("Reconc: "))
    if (notice) return console.error(notice)
    if (result.aborted || (result.code === 0 && !result.timedOut && !result.truncated && !result.invalidUTF8)) return
    const cause = result.timedOut ? "the hook timed out" : "the hook failed"
    const key = payload.session_id + "\0" + cause
    if (reportedLosses.has(key)) return
    if (reportedLosses.size >= 256) reportedLosses.clear()
    reportedLosses.add(key)
    console.error("Reconc: a tool result was not recorded because " + cause + ". Stop checks the files themselves.")
  }

  const shouldBlockFailure = (event, result) => {
    const budget = routeBudgets[event] || { errorPolicy: "block", timeoutPolicy: "block" }
    if (result.timedOut) return budget.timeoutPolicy === "block"
    if (result.invalidUTF8 || result.truncated) return budget.errorPolicy === "block"
    return result.code !== 0 && budget.errorPolicy === "block"
  }

  // Concurrent hooks and lifecycle events for one session share a single
  // in-flight start instead of each starting the session.
  const ensureSession = async (sessionID) => {
    const id = sessionID || fallbackSessionID
    if (startedSessions.has(id)) return id
    let start = startingSessions.get(id)
    if (!start) {
      start = (async () => {
        const event = "opencode-session-start"
        const result = await run(event, { session_id: id, reconc_runtime: "opencode" })
        if (shouldBlockFailure(event, result)) throw new Error(result.stderr || result.stdout || "reconc session start failed")
        if (result.code === 0) startedSessions.add(id)
      })()
      startingSessions.set(id, start)
      start.then(() => startingSessions.delete(id), () => startingSessions.delete(id))
    }
    await start
    return id
  }

  const toolPayload = (input, output, phase) => {
    const toolName = normalizeTool(input?.tool || output?.tool)
    const hostTool = typeof input?.tool === "string" ? input.tool : typeof output?.tool === "string" ? output.tool : ""
    let toolInput = output?.args || input?.args || {}
    // The patch tool carries every add/update/delete path inside patchText;
    // the runtime reads apply_patch paths from the command field.
    if (toolName === "apply_patch" && typeof toolInput?.patchText === "string" && toolInput.command === undefined) {
      toolInput = { ...toolInput, command: toolInput.patchText }
    }
    const metadata = output?.metadata && typeof output.metadata === "object" && !Array.isArray(output.metadata) ? output.metadata : {}
    const response = {
      title: output?.title || "",
      output: output?.output ?? output?.result ?? output?.response ?? "",
      metadata,
    }
    if (toolName === "Bash") {
      const hasExit = Object.hasOwn(metadata, "exit")
      const exit = metadata.exit
      const directExit = output?.exit_code ?? output?.exitCode
      if (hasExit && Number.isSafeInteger(exit) && (directExit === undefined || directExit === exit)) {
        response.exit_code = exit
        response.success = exit === 0
      } else {
        response.success = false
        response.error = hasExit && exit !== null ? "invalid authoritative shell exit status" : "missing authoritative shell exit status"
      }
      if (output?.error) {
        response.success = false
        response.error = String(output.error)
      }
    }
    const completedOutcome = output?.isError === true || output?.error || response.success === false
      ? "failure"
      : "success"
    const payload = {
      session_id: sessionIDFrom(input) || fallbackSessionID,
      cwd: directory || repo,
      reconc_runtime: "opencode",
      tool_name: toolName,
      tool_input: toolInput,
      tool_response: response,
      reconc_mcp: {
        platform: "opencode",
        tool: hostTool,
        observed: false,
        blocking_pre_hook: true,
        input_valid: !!toolInput && typeof toolInput === "object" && !Array.isArray(toolInput),
        ...(phase === "after" ? { outcome: completedOutcome } : {}),
      },
    }
    return payload
  }

  const failurePayload = (part) => ({
    session_id: part?.sessionID || fallbackSessionID,
    cwd: directory || repo,
    reconc_runtime: "opencode",
    tool_name: normalizeTool(part?.tool),
    tool_input: part?.state?.input || {},
    tool_response: { error: part?.state?.error || "tool execution failed", metadata: part?.state?.metadata || {} },
    error: String(part?.state?.error || "tool execution failed"),
    reconc_mcp: {
      platform: "opencode",
      tool: typeof part?.tool === "string" ? part.tool : "",
      observed: false,
      blocking_pre_hook: true,
      input_valid: !!part?.state?.input && typeof part.state.input === "object" && !Array.isArray(part.state.input),
      outcome: "failure",
    },
  })

  const denied = (event, result) => {
    if (shouldBlockFailure(event, result)) return true
    if (result.code !== 0) return false
    if (!result.stdout) return false
    try {
      const body = JSON.parse(result.stdout)
      return body?.behavior === "deny" || body?.permissionDecision === "deny" || body?.hookSpecificOutput?.decision?.behavior === "deny"
    } catch {
      return false
    }
  }

  const contextFrom = (result) => {
    if (!result?.stdout) return ""
    try {
      const body = JSON.parse(result.stdout)
      return body?.additionalContext || body?.hookSpecificOutput?.additionalContext || body?.reason || ""
    } catch {
      return ""
    }
  }

  const continuationFrom = (result, limit) => {
    if (!result || result.code !== 0 || result.timedOut || result.truncated || result.invalidUTF8) {
      return { valid: false, reason: "" }
    }
    if (!result.stdout) return { valid: true, reason: "" }
    try {
      const body = JSON.parse(result.stdout)
      const candidate = body?.additionalContext || body?.hookSpecificOutput?.additionalContext || body?.reason || ""
      if (typeof candidate !== "string") return { valid: false, reason: "" }
      return { valid: true, reason: boundedText(candidate.trim(), limit) }
    } catch {
      return { valid: false, reason: "" }
    }
  }

  const collectText = (value, output = []) => {
    if (!value) return output
    if (typeof value === "string") {
      output.push(value)
      return output
    }
    if (Array.isArray(value)) {
      for (const item of value) collectText(item, output)
      return output
    }
    if (typeof value !== "object") return output
    for (const key of ["text", "content", "message"]) {
      if (typeof value[key] === "string") output.push(value[key])
    }
    for (const key of ["parts", "children"]) collectText(value[key], output)
    return output
  }

  const rememberTerminalFailure = (part) => {
    const key = [part?.sessionID, part?.messageID, part?.callID || part?.id].filter(Boolean).join(":")
    if (!key || terminalToolFailures.has(key)) return false
    if (terminalToolFailures.size >= maxRememberedToolFailures) terminalToolFailures.delete(terminalToolFailures.values().next().value)
    terminalToolFailures.add(key)
    return true
  }

  const continuationState = (sessionID) => {
    const current = continuationStates.get(sessionID)
    if (current) {
      current.lastTouched = ++continuationTouch
      return current
    }
    if (continuationStates.size >= maxContinuationSessions) {
      let evictID = ""
      let evictTouch = Number.POSITIVE_INFINITY
      for (const [candidateID, candidate] of continuationStates) {
        if (!candidate.inFlight && candidate.lastTouched < evictTouch) {
          evictID = candidateID
          evictTouch = candidate.lastTouched
        }
      }
      if (!evictID) {
        if (!capacityDiagnosticActive) {
          capacityDiagnosticActive = true
          console.error("reconc continuation: state capacity unavailable")
        }
        return undefined
      }
      continuationStates.delete(evictID)
    }
    capacityDiagnosticActive = false
    const state = {
      inFlight: false,
      activityGeneration: 0,
      handledGeneration: -1,
      continuationCount: 0,
      lastDelivery: "none",
      lastTouched: ++continuationTouch,
      injectedMessageIDs: new Set(),
    }
    continuationStates.set(sessionID, state)
    return state
  }

  const sessionHash = (sessionID) => {
    let hash = 2166136261
    for (const byte of new TextEncoder().encode(sessionID)) {
      hash ^= byte
      hash = Math.imul(hash, 16777619)
    }
    return (hash >>> 0).toString(16).padStart(8, "0")
  }

  const reportContinuation = async (sessionID, state, delivery) => {
    state.lastDelivery = delivery
    const event = "opencode-continuation-" + delivery
    await run(event, {
      session_id: sessionID,
      reconc_runtime: "opencode",
      continuation_delivery: delivery,
    })
    if (delivery !== "accepted") {
      console.error("reconc continuation: host=opencode session=" + sessionHash(sessionID) + " route=opencode-stop delivery=" + delivery)
    }
  }

  const markActivity = (sessionID) => {
    const state = continuationState(sessionID)
    if (!state) return
    state.activityGeneration += 1
  }

  const handleStop = async (event) => {
    const sessionID = await ensureSession(sessionIDFrom(event))
    const state = continuationState(sessionID)
    if (!state) return
    if (state.inFlight) return
    if (state.handledGeneration === state.activityGeneration) {
      if (state.lastDelivery !== "suppressed") await reportContinuation(sessionID, state, "suppressed")
      return
    }
    state.handledGeneration = state.activityGeneration
    state.inFlight = true
    state.lastTouched = ++continuationTouch
    const stopEvent = "opencode-stop"
    try {
      const result = await run(stopEvent, { session_id: sessionID, reconc_runtime: "opencode" })
      const budget = routeBudgets[stopEvent] || { maxOutputBytes: 8192, maxContinuations: 0 }
      if (result.code !== 0 || result.timedOut) {
        await reportContinuation(sessionID, state, "failed")
        return
      }
      const continuation = continuationFrom(result, budget.maxOutputBytes)
      if (!continuation.valid) {
        await reportContinuation(sessionID, state, "failed")
        return
      }
      if (!continuation.reason) {
        state.lastDelivery = "none"
        if (result.stderr.startsWith("Reconc: ")) console.error(result.stderr.split("\n", 1)[0])
        return
      }
      if (!Number.isSafeInteger(budget.maxContinuations) || budget.maxContinuations <= 0 ||
          state.continuationCount >= budget.maxContinuations) {
        await reportContinuation(sessionID, state, "suppressed")
        return
      }
      if (typeof client?.session?.promptAsync !== "function") {
        await reportContinuation(sessionID, state, "unavailable")
        return
      }
      const messageID = "msg_reconc_" + crypto.randomUUID().replaceAll("-", "")
      state.injectedMessageIDs.add(messageID)
      let acceptance
      try {
        acceptance = await client.session.promptAsync({
          sessionID,
          messageID,
          parts: [{ type: "text", text: continuation.reason }],
        })
      } catch {
        state.injectedMessageIDs.delete(messageID)
        await reportContinuation(sessionID, state, "failed")
        return
      }
      if (!acceptance || acceptance.error || acceptance.response?.ok !== true || acceptance.response?.status !== 204) {
        state.injectedMessageIDs.delete(messageID)
        await reportContinuation(sessionID, state, "failed")
        return
      }
      state.continuationCount += 1
      await reportContinuation(sessionID, state, "accepted")
    } finally {
      state.inFlight = false
      state.lastTouched = ++continuationTouch
    }
  }

  return {
    dispose: async () => {
      await workerTransport.close()
    },
    "chat.message": async (input, output) => {
      const sessionID = await ensureSession(input?.sessionID)
      const state = continuationState(sessionID)
      const injected = state?.injectedMessageIDs?.delete(input?.messageID) === true
      if (!injected) {
        markActivity(sessionID)
        if (state) state.continuationCount = 0
      }
      await run("opencode-user-prompt-submit", {
        session_id: sessionID,
        reconc_runtime: "opencode",
        prompt: collectText(output?.parts || []).join("\n"),
      })
    },
    "tool.execute.before": async (input, output) => {
      const sessionID = await ensureSession(sessionIDFrom(input))
      markActivity(sessionID)
      const event = "opencode-pre-tool-use"
      const result = await run(event, toolPayload(input, output, "before"))
      if (shouldBlockFailure(event, result)) throw new Error(result.stderr || result.stdout || "reconc blocked tool execution")
    },
    "tool.execute.after": async (input, output) => {
      await ensureSession(sessionIDFrom(input))
      await observe("opencode-post-tool-use", toolPayload(input, output, "after"))
    },
    "permission.ask": async (input, output) => {
      const sessionID = await ensureSession(sessionIDFrom(input))
      const patterns = Array.isArray(input?.pattern) ? input.pattern : [input?.pattern].filter(Boolean)
      const event = "opencode-permission-request"
      const result = await run(event, {
        session_id: sessionID,
        reconc_runtime: "opencode",
        tool_name: normalizeTool(input?.type || input?.metadata?.tool),
        tool_input: { file_path: patterns[0] || "", command: input?.title || patterns[0] || "", pattern: patterns },
      })
      if (denied(event, result)) output.status = "deny"
    },
    "experimental.session.compacting": async (input, output) => {
      const sessionID = await ensureSession(sessionIDFrom(input))
      const result = await run("opencode-pre-compaction", { session_id: sessionID, reconc_runtime: "opencode" })
      const context = contextFrom(result)
      if (context && Array.isArray(output?.context)) output.context.push(context)
    },
    event: async ({ event }) => {
      const sessionID = sessionIDFrom(event) || fallbackSessionID
      if (event?.type === "message.part.updated") {
        const part = event?.properties?.part
        if (part?.type === "tool" && part?.state?.status === "error" && rememberTerminalFailure(part)) {
          await ensureSession(part?.sessionID || sessionID)
          await observe("opencode-post-tool-use-failure", failurePayload(part))
        }
      } else if (event?.type === "session.created") {
        await ensureSession(sessionID)
      } else if (event?.type === "session.compacted") {
        await run("opencode-post-compaction", { session_id: sessionID, reconc_runtime: "opencode" })
      } else if (event?.type === "session.deleted") {
        await run("opencode-session-end", { session_id: sessionID, reconc_runtime: "opencode" })
        startedSessions.delete(sessionID)
        continuationStates.delete(sessionID)
        if (startedSessions.size === 0) await workerTransport.suspend()
      } else if (event?.type === "session.idle") {
        await handleStop(event)
      }
    },
  }
}

const textOf = (content) => {
  if (typeof content === "string") return content
  if (!Array.isArray(content)) return ""
  return content.map((part) => (typeof part?.text === "string" ? part.text : "")).filter(Boolean).join("\n")
}

// 2.x ends an agent run with a durable execution event; a run that ended
// because the user interrupted it never reaches the stop gate, so it cannot
// be continued against the user's choice.
const openCodeV1EventType = (event) => {
  switch (event?.type) {
    case "session.created":
    case "session.deleted":
      return event.type
    case "session.compaction.ended":
      return "session.compacted"
    case "session.execution.succeeded":
    case "session.execution.failed":
      return "session.idle"
    default:
      return ""
  }
}

// The 2.x event stream carries every session the server runs, including
// other projects'; lifecycle events reach the adapter only for sessions this
// plugin instance has seen through its own location-bound hooks.
const maxTrackedSessions = 4096

const trackedSessions = (limit) => {
  const sessions = new Set()
  return {
    track(sessionID) {
      if (typeof sessionID !== "string" || !sessionID) return
      sessions.delete(sessionID)
      if (sessions.size >= limit) sessions.delete(sessions.values().next().value)
      sessions.add(sessionID)
    },
    has: (sessionID) => sessions.has(sessionID),
    forget: (sessionID) => sessions.delete(sessionID),
  }
}

const ReconcOpenCodeSetup = async (ctx) => {
  const location = ctx?.location || {}
  const sessions = trackedSessions(maxTrackedSessions)
  const track = sessions.track
  const ownsEvent = (event) => {
    if (!sessions.has(event?.data?.sessionID)) return false
    const directory = event?.location?.directory
    return !directory || !location.directory || directory === location.directory
  }
  const hooks = await ReconcOpenCodeServer({
    directory: location.directory,
    worktree: location.worktree,
    client: {
      session: {
        // 2.x admits a queued prompt durably and returns its record; the
        // shared adapter expects 1.x promptAsync acceptance.
        promptAsync: async ({ sessionID, messageID, parts }) => {
          await ctx.session.prompt({
            sessionID,
            text: textOf(parts),
            delivery: "queue",
            metadata: { reconc_message_id: messageID },
          })
          return { response: { ok: true, status: 204 } }
        },
      },
    },
  })
  await ctx.session.hook("prompt", async (event) => {
    track(event?.sessionID)
    const injected = event?.metadata?.reconc_message_id
    await hooks["chat.message"](
      { sessionID: event?.sessionID, messageID: typeof injected === "string" ? injected : event?.messageID },
      { parts: [{ type: "text", text: event?.prompt?.text || "" }] },
    )
  })
  await ctx.tool.hook("execute.before", async (event) => {
    track(event?.sessionID)
    await hooks["tool.execute.before"](
      { tool: event?.tool, sessionID: event?.sessionID, callID: event?.id },
      { args: event?.input },
    )
  })
  await ctx.tool.hook("execute.after", async (event) => {
    track(event?.sessionID)
    if (event?.status === "error") {
      await hooks.event({ event: { type: "message.part.updated", properties: { part: {
        type: "tool", tool: event.tool, sessionID: event.sessionID, messageID: event.messageID, callID: event.id,
        state: { status: "error", input: event.input, error: String(event.error?.message || event.error || "tool execution failed"), metadata: {} },
      } } } })
      return
    }
    const result = event?.result || {}
    await hooks["tool.execute.after"](
      { tool: event?.tool, sessionID: event?.sessionID, callID: event?.id },
      {
        args: event?.input,
        output: textOf(result.content),
        metadata: result.metadata && typeof result.metadata === "object" && !Array.isArray(result.metadata) ? result.metadata : {},
      },
    )
  })
  await ctx.permission.hook("evaluate", async (event) => {
    track(event?.sessionID)
    const resources = Array.isArray(event?.resources) ? event.resources : []
    const output = { status: "ask" }
    await hooks["permission.ask"](
      { sessionID: event?.sessionID, type: event?.action, pattern: resources, title: resources[0] || "", metadata: event?.metadata || {} },
      output,
    )
    if (output.status === "deny") {
      event.effect = "deny"
      event.message = "Reconc denied this permission request."
    }
  })
  await ctx.session.hook("compaction", async (event) => {
    track(event?.sessionID)
    const output = { context: [] }
    await hooks["experimental.session.compacting"]({ sessionID: event?.sessionID }, output)
    if (!Array.isArray(event?.system)) return
    for (const text of output.context) {
      if (typeof text === "string" && text) event.system.push({ type: "text", text })
    }
  })
  const controller = new AbortController()
  const events = (async () => {
    try {
      for await (const event of ctx.event.subscribe({ signal: controller.signal })) {
        // One failing event must not end lifecycle and continuation handling
        // for every later event.
        try {
          const type = openCodeV1EventType(event)
          if (!type || !ownsEvent(event)) continue
          await hooks.event({ event: { type, properties: event?.data || {} } })
          if (type === "session.deleted") sessions.forget(event.data.sessionID)
        } catch (error) {
          console.error("reconc OpenCode event handling failed: " + String(error))
        }
      }
    } catch (error) {
      if (!controller.signal.aborted) console.error("reconc OpenCode event stream ended: " + String(error))
    }
  })()
  return async () => {
    controller.abort()
    await events
    await hooks.dispose()
  }
}

export default { id: "reconc", server: ReconcOpenCodeServer, setup: ReconcOpenCodeSetup }
