// Managed by reconc. Project-local Pi policy extension.
// Policy, evidence, and continuation decisions stay in Reconc's Go runtime.

import type {
  ExtensionAPI,
  ExtensionContext,
  ToolCallEvent,
  ToolCallEventResult,
  ToolResultEvent,
  UserBashEventResult,
} from "@earendil-works/pi-coding-agent"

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

type JsonObject = Record<string, unknown>

interface RouteBudget {
  timeoutMilliseconds: number
  maxOutputBytes: number
  errorPolicy: "allow" | "block" | "host"
  timeoutPolicy: "allow" | "block" | "host"
  maxContinuations?: number
}

interface RunResult {
  code: number
  stdout: string
  stderr: string
  timedOut: boolean
  aborted: boolean
  truncated: boolean
  invalidUTF8: boolean
}

const routeBudgets: Record<string, RouteBudget> = {"pi-before-settle":{"timeoutMilliseconds":30000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow","maxContinuations":10},"pi-continuation-failed":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow","maxContinuations":10},"pi-continuation-requested":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow","maxContinuations":10},"pi-continuation-suppressed":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow","maxContinuations":10},"pi-post-compaction":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"pi-post-tool-use":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"pi-post-tool-use-failure":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"pi-pre-compaction":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"pi-pre-tool-use":{"timeoutMilliseconds":10000,"maxOutputBytes":8192,"errorPolicy":"block","timeoutPolicy":"block"},"pi-session-end":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"pi-session-start":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"pi-stop":{"timeoutMilliseconds":30000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow","maxContinuations":10},"pi-user-bash":{"timeoutMilliseconds":10000,"maxOutputBytes":8192,"errorPolicy":"block","timeoutPolicy":"block"},"pi-user-prompt-submit":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"}}
const defaultBudget: RouteBudget = {
  timeoutMilliseconds: 5000,
  maxOutputBytes: 8192,
  errorPolicy: "block",
  timeoutPolicy: "block",
}

const isRecord = (value: unknown): value is JsonObject =>
  !!value && typeof value === "object" && !Array.isArray(value)

const failureReason = (event: string, result: RunResult, signal?: AbortSignal): string => {
  const budget = routeBudgets[event] ?? defaultBudget
  if (result.aborted) {
    // Only the host's own abort ends the event. A closed worker judged nothing.
    if (signal?.aborted || budget.errorPolicy !== "block") return ""
    return result.stderr || "Reconc stopped before it judged this Pi event"
  }
  if (result.timedOut && budget.timeoutPolicy === "block") return "Reconc timed out while evaluating this Pi event"
  if ((result.invalidUTF8 || result.truncated) && budget.errorPolicy === "block") return "Reconc returned an invalid or oversized Pi response"
  if (result.code !== 0 && budget.errorPolicy === "block") {
    return result.stderr || result.stdout || "Reconc could not evaluate this Pi event"
  }
  return ""
}

const parseObject = (text: string): JsonObject | undefined => {
  try {
    const value: unknown = JSON.parse(text)
    return isRecord(value) ? value : undefined
  } catch {
    return undefined
  }
}

const sessionPayload = (ctx: ExtensionContext, hookEventName: string, extra: JsonObject = {}): JsonObject => ({
  hook_event_name: hookEventName,
  session_id: ctx.sessionManager.getSessionId(),
  session_file: ctx.sessionManager.getSessionFile(),
  cwd: ctx.cwd,
  ...extra,
})

const toolPayload = (
  ctx: ExtensionContext,
  event: ToolCallEvent | ToolResultEvent,
  hookEventName: string,
  extra: JsonObject = {},
): JsonObject => sessionPayload(ctx, hookEventName, {
  tool_name: event.toolName,
  tool_input: event.input,
  tool_call_id: event.toolCallId,
  ...extra,
})

// Pi 1.x settles through agent_before_settle, whose result can append
// entries and continue the run natively; older hosts only emit agent_settled.
interface BeforeSettleEvent {
  entries?: unknown[]
  outcome?: "completed" | "aborted" | "error"
}

interface BeforeSettleResult {
  entries: unknown[]
  continue: boolean
}

interface SettledEvent {
  aborted?: boolean
}

interface ContinuationState {
  nativeSettle: boolean
  inFlight: boolean
  activityGeneration: number
  handledGeneration: number
  continuationCount: number
  pendingInjectedInputs: number
  lastDelivery: "none" | "requested" | "failed" | "suppressed"
  lastTouched: number
}

const continuationStates = new Map<string, ContinuationState>()
const maxContinuationSessions = 1024
let continuationTouch = 0
let capacityDiagnosticActive = false

const openSessions = new Map<string, Set<string>>()
const workerTransports = new Map<string, ReturnType<typeof createReconcWorkerTransport>>()
const workerTransport = (repo: string): ReturnType<typeof createReconcWorkerTransport> => {
  const existing = workerTransports.get(repo)
  if (existing) return existing
  const created = createReconcHookClient(repo, "Pi canceled the Reconc hook")
  workerTransports.set(repo, created)
  return created
}
const run = (event: string, payload: JsonObject, repo: string, signal?: AbortSignal): Promise<RunResult> =>
  workerTransport(repo).run(event, payload, signal)

const toolDecision = (event: string, result: RunResult, signal?: AbortSignal): ToolCallEventResult | undefined => {
  const failure = failureReason(event, result, signal)
  if (failure) return { block: true, reason: failure }
  if (!result.stdout) return undefined
  const body = parseObject(result.stdout)
  if (body?.decision === "block" && typeof body.reason === "string" && body.reason.trim() !== "") {
    return { block: true, reason: body.reason.trim() }
  }
  return { block: true, reason: "Reconc returned an invalid Pi pre-tool response" }
}

const continuationState = (sessionID: string): ContinuationState | undefined => {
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
        console.error("reconc Pi continuation state capacity unavailable")
      }
      return undefined
    }
    continuationStates.delete(evictID)
  }
  capacityDiagnosticActive = false
  const state: ContinuationState = {
    nativeSettle: false,
    inFlight: false,
    activityGeneration: 0,
    handledGeneration: -1,
    continuationCount: 0,
    pendingInjectedInputs: 0,
    lastDelivery: "none",
    lastTouched: ++continuationTouch,
  }
  continuationStates.set(sessionID, state)
  return state
}

// showNotice passes a line for the person on. Hosts without a user interface
// get it on stderr.
const showNotice = (ctx: ExtensionContext, result: RunResult): void => {
  const notice = result.stderr.split("\n").find((line) => line.startsWith("Reconc: "))
  if (!notice) return
  if (ctx.hasUI) ctx.ui.notify(notice, "warning")
  else console.error(notice)
}

const markActivity = (sessionID: string): void => {
  const state = continuationState(sessionID)
  if (state) state.activityGeneration += 1
}

const continuationFrom = (result: RunResult, limit: number): { valid: boolean; reason: string } => {
  if (result.code !== 0 || result.timedOut || result.aborted || result.truncated || result.invalidUTF8) {
    return { valid: false, reason: "" }
  }
  if (!result.stdout) return { valid: true, reason: "" }
  const body = parseObject(result.stdout)
  const candidate = body?.additionalContext ??
    (isRecord(body?.hookSpecificOutput) ? body.hookSpecificOutput.additionalContext : undefined) ??
    body?.reason
  if (typeof candidate !== "string") return { valid: false, reason: "" }
  return { valid: true, reason: boundedText(candidate.trim(), limit) }
}

export default function ReconcPiExtension(pi: ExtensionAPI): void {
  const reportedLosses = new Set<string>()
  const observe = async (event: string, payload: JsonObject, ctx: ExtensionContext, signal?: AbortSignal): Promise<void> => {
    const result = await run(event, payload, ctx.cwd, signal)
    showNotice(ctx, result)
    if (!result.aborted && (result.code !== 0 || result.timedOut || result.truncated || result.invalidUTF8)) {
      const loss = ctx.sessionManager.getSessionId() + "\0" + event
      if (reportedLosses.has(loss)) return
      if (reportedLosses.size >= 256) reportedLosses.clear()
      reportedLosses.add(loss)
      console.error("reconc Pi observation failed open: " + event)
    }
  }

  const reportContinuation = async (
    ctx: ExtensionContext,
    state: ContinuationState,
    delivery: "requested" | "failed" | "suppressed",
  ): Promise<void> => {
    state.lastDelivery = delivery
    const result = await run("pi-continuation-" + delivery, sessionPayload(ctx, "agent_settled", {
      continuation_delivery: delivery,
    }), ctx.cwd)
    if (result.code !== 0 || result.timedOut || result.truncated || result.invalidUTF8) {
      console.error("reconc Pi continuation observation failed: " + delivery)
    }
  }

  // stopContinuation runs the stop gate once per activity generation and
  // returns the instruction to deliver, or undefined when this settle needs
  // none; suppressed and failed deliveries are reported here.
  const stopContinuation = async (
    ctx: ExtensionContext,
    state: ContinuationState,
    route: string,
    hookEventName: string,
  ): Promise<string | undefined> => {
    if (state.handledGeneration === state.activityGeneration) {
      if (state.lastDelivery !== "suppressed") await reportContinuation(ctx, state, "suppressed")
      return undefined
    }
    state.handledGeneration = state.activityGeneration
    const result = await run(route, sessionPayload(ctx, hookEventName, {
      stop_hook_active: false,
    }), ctx.cwd)
    const budget = routeBudgets[route] ?? defaultBudget
    const continuation = continuationFrom(result, budget.maxOutputBytes)
    if (!continuation.valid) {
      await reportContinuation(ctx, state, "failed")
      return undefined
    }
    if (!continuation.reason) {
      state.lastDelivery = "none"
      showNotice(ctx, result)
      return undefined
    }
    if (!Number.isSafeInteger(budget.maxContinuations) || (budget.maxContinuations ?? 0) <= 0 ||
        state.continuationCount >= (budget.maxContinuations ?? 0)) {
      await reportContinuation(ctx, state, "suppressed")
      return undefined
    }
    return continuation.reason
  }

  // handleStop delivers a continuation on hosts without agent_before_settle by
  // injecting the instruction as the next user message.
  const handleStop = async (ctx: ExtensionContext): Promise<void> => {
    const state = continuationState(ctx.sessionManager.getSessionId())
    if (!state || state.inFlight || state.nativeSettle) return
    state.inFlight = true
    state.lastTouched = ++continuationTouch
    try {
      const reason = await stopContinuation(ctx, state, "pi-stop", "agent_settled")
      if (!reason) return
      state.pendingInjectedInputs += 1
      try {
        pi.sendUserMessage(reason)
      } catch {
        state.pendingInjectedInputs -= 1
        await reportContinuation(ctx, state, "failed")
        return
      }
      state.continuationCount += 1
      await reportContinuation(ctx, state, "requested")
    } finally {
      state.inFlight = false
      state.lastTouched = ++continuationTouch
    }
  }

  // handleBeforeSettle continues the run natively: the host appends the
  // instruction before settling and starts the next provider request, so the
  // later agent_settled event needs no injected input.
  const handleBeforeSettle = async (event: BeforeSettleEvent, ctx: ExtensionContext): Promise<BeforeSettleResult | undefined> => {
    const state = continuationState(ctx.sessionManager.getSessionId())
    if (!state) return undefined
    state.nativeSettle = true
    // An aborted run (Esc) settles without a continuation, like agent_settled.
    if (event.outcome === "aborted") {
      state.handledGeneration = state.activityGeneration
      return undefined
    }
    if (state.inFlight) return undefined
    state.inFlight = true
    state.lastTouched = ++continuationTouch
    try {
      const reason = await stopContinuation(ctx, state, "pi-before-settle", "agent_before_settle")
      if (!reason) return undefined
      state.continuationCount += 1
      await reportContinuation(ctx, state, "requested")
      return {
        entries: [...(event.entries ?? []), {
          type: "custom_message", customType: "reconc-stop", content: reason, display: false,
        }],
        continue: true,
      }
    } finally {
      state.inFlight = false
      state.lastTouched = ++continuationTouch
    }
  }

  pi.on("session_start", async (event, ctx) => {
    if (workerTransports.get(ctx.cwd)?.isClosed()) workerTransports.delete(ctx.cwd)
    openSessions.set(ctx.cwd, (openSessions.get(ctx.cwd) ?? new Set<string>()).add(ctx.sessionManager.getSessionId()))
    continuationState(ctx.sessionManager.getSessionId())
    await observe("pi-session-start", sessionPayload(ctx, "session_start", {
      reason: event.reason,
      previous_session_file: event.previousSessionFile,
    }), ctx)
  })

  pi.on("input", async (event, ctx) => {
    const state = continuationState(ctx.sessionManager.getSessionId())
    if (event.source === "extension" && state && state.pendingInjectedInputs > 0) {
      state.pendingInjectedInputs -= 1
    } else {
      markActivity(ctx.sessionManager.getSessionId())
      if (state) state.continuationCount = 0
    }
    await observe("pi-user-prompt-submit", sessionPayload(ctx, "input", {
      prompt: event.text,
      input_source: event.source,
      streaming_behavior: event.streamingBehavior,
      image_count: event.images?.length ?? 0,
    }), ctx, ctx.signal)
  })

  pi.on("tool_call", async (event, ctx) => {
    markActivity(ctx.sessionManager.getSessionId())
    const route = "pi-pre-tool-use"
    const result = await run(route, toolPayload(ctx, event, "tool_call"), ctx.cwd, ctx.signal)
    return toolDecision(route, result, ctx.signal)
  })

  pi.on("tool_result", async (event, ctx) => {
    const route = event.isError ? "pi-post-tool-use-failure" : "pi-post-tool-use"
    const errorText = event.isError
      ? event.content.filter((item) => item.type === "text").map((item) => item.text).join("\n") || "Pi tool execution failed"
      : ""
    const exitCode = event.toolName === "bash" && !event.isError ? 0 : undefined
    await observe(route, toolPayload(ctx, event, "tool_result", {
      is_error: event.isError,
      error: errorText,
      tool_response: {
        content: event.content,
        details: event.details,
        usage: event.usage,
        success: !event.isError,
        ...(exitCode === undefined ? {} : { exit_code: exitCode }),
        ...(errorText === "" ? {} : { error: errorText }),
      },
    }), ctx, ctx.signal)
  })

  pi.on("user_bash", async (event, ctx): Promise<UserBashEventResult | undefined> => {
    markActivity(ctx.sessionManager.getSessionId())
    const route = "pi-user-bash"
    const result = await run(route, sessionPayload(ctx, "user_bash", {
      tool_name: "bash",
      tool_input: { command: event.command },
      user_bash_cwd: event.cwd,
      exclude_from_context: event.excludeFromContext,
    }), ctx.cwd, ctx.signal)
    const decision = toolDecision(route, result, ctx.signal)
    if (!decision?.block) return undefined
    return {
      result: {
        output: decision.reason || "Reconc blocked this Pi shell command",
        exitCode: 2,
        cancelled: false,
        truncated: false,
      },
    }
  })

  pi.on("session_before_compact", async (event, ctx) => {
    await observe("pi-pre-compaction", sessionPayload(ctx, "session_before_compact", {
      reason: event.reason,
      will_retry: event.willRetry,
    }), ctx, event.signal)
  })

  pi.on("session_compact", async (event, ctx) => {
    await observe("pi-post-compaction", sessionPayload(ctx, "session_compact", {
      reason: event.reason,
      will_retry: event.willRetry,
      from_extension: event.fromExtension,
    }), ctx)
  })

  pi.on("agent_before_settle", async (event: BeforeSettleEvent, ctx: ExtensionContext) =>
    await handleBeforeSettle(event, ctx))

  pi.on("agent_settled", async (event: SettledEvent, ctx: ExtensionContext) => {
    // Esc ends the run; continuing would restart the agent against the
    // user's abort, so the settle only records that it was handled.
    if (event.aborted === true) {
      const state = continuationState(ctx.sessionManager.getSessionId())
      if (state) state.handledGeneration = state.activityGeneration
      return
    }
    await handleStop(ctx)
  })

  pi.on("session_shutdown", async (event, ctx) => {
    await observe("pi-session-end", sessionPayload(ctx, "session_shutdown", {
      reason: event.reason,
      target_session_file: event.targetSessionFile,
    }), ctx)
    // Sessions of one process share the worker of a directory. The closed entry
    // stays: a late event must not start another worker.
    const open = openSessions.get(ctx.cwd)
    open?.delete(ctx.sessionManager.getSessionId())
    if (!open?.size) await workerTransports.get(ctx.cwd)?.close()
    continuationStates.delete(ctx.sessionManager.getSessionId())
  })
}
