// Managed by reconc. Project-local Oh My Pi policy extension.
// Policy, evidence, and continuation decisions stay in Reconc's Go runtime.

import type {
  ExtensionAPI,
  ExtensionContext,
  SessionStopEventResult,
  ToolCallEvent,
  ToolCallEventResult,
  ToolResultEvent,
  UserBashEvent,
  UserBashEventResult,
  UserPythonEvent,
} from "@oh-my-pi/pi-coding-agent"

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

const routeBudgets: Record<string, RouteBudget> = {"omp-permission-request":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"omp-permission-result":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"omp-post-compaction":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"omp-post-tool-use":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"omp-post-tool-use-failure":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"omp-pre-compaction":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"omp-pre-tool-use":{"timeoutMilliseconds":10000,"maxOutputBytes":8192,"errorPolicy":"block","timeoutPolicy":"block"},"omp-session-end":{"timeoutMilliseconds":1000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"omp-session-start":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"omp-stop":{"timeoutMilliseconds":29000,"maxOutputBytes":8192,"errorPolicy":"block","timeoutPolicy":"block","maxContinuations":8},"omp-user-bash":{"timeoutMilliseconds":10000,"maxOutputBytes":8192,"errorPolicy":"block","timeoutPolicy":"block"},"omp-user-prompt-submit":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"omp-user-python":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"}}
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
    return result.stderr || "Reconc stopped before it judged this OMP event"
  }
  if (result.timedOut && budget.timeoutPolicy === "block") return "Reconc timed out while evaluating this OMP event"
  if ((result.invalidUTF8 || result.truncated) && budget.errorPolicy === "block") return "Reconc returned an invalid or oversized OMP response"
  if (result.code !== 0 && budget.errorPolicy === "block") {
    return result.stderr || result.stdout || "Reconc could not evaluate this OMP event"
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

const toolDecision = (event: string, result: RunResult, signal?: AbortSignal): ToolCallEventResult | undefined => {
  const failure = failureReason(event, result, signal)
  if (failure) return { block: true, reason: failure }
  if (!result.stdout) return undefined
  const body = parseObject(result.stdout)
  if (body?.decision === "block" && typeof body.reason === "string" && body.reason.trim() !== "") {
    return { block: true, reason: body.reason.trim() }
  }
  return { block: true, reason: "Reconc returned an invalid OMP pre-tool response" }
}

// OMP caps only the native continue form at its continuation limit; a
// Claude-style decision:"block" continues without bound. Every Reconc Stop
// continuation therefore uses the native form so the host cap applies.
const continueSession = (context: string): SessionStopEventResult => ({ continue: true, additionalContext: context })

const stopDecision = (event: string, result: RunResult): SessionStopEventResult | undefined => {
  if (result.aborted) return undefined
  const failure = failureReason(event, result)
  if (failure) return continueSession(failure)
  if (!result.stdout) return undefined
  const body = parseObject(result.stdout)
  if (body?.decision === "block" && typeof body.reason === "string" && body.reason.trim() !== "") {
    return continueSession(body.reason.trim())
  }
  if (body?.continue === true && typeof body.additionalContext === "string" && body.additionalContext.trim() !== "") {
    return continueSession(body.additionalContext.trim())
  }
  return continueSession("Reconc returned an invalid OMP Stop response")
}

export default function ReconcOMPExtension(pi: ExtensionAPI): void {
  const workerTransports = new Map<string, ReturnType<typeof createReconcWorkerTransport>>()
  const pendingResults = new Map<string, { toolName: string; input: JsonObject } | null>()
  const workerTransport = (repo: string): ReturnType<typeof createReconcWorkerTransport> => {
    const existing = workerTransports.get(repo)
    if (existing) return existing
    const created = createReconcHookClient(repo, "OMP canceled the Reconc hook")
    workerTransports.set(repo, created)
    return created
  }
  const run = (event: string, payload: JsonObject, repo: string, signal?: AbortSignal): Promise<RunResult> =>
    workerTransport(repo).run(event, payload, signal)
  const closeWorkerTransports = async (): Promise<void> => {
    // Closed entries stay: a late event must not start another worker.
    await Promise.all([...workerTransports.values()].map((transport) => transport.close()))
  }

  // showNotice passes a line for the person on.
  const showNotice = (ctx: ExtensionContext, result: RunResult): void => {
    const notice = result.stderr.split("\n").find((line) => line.startsWith("Reconc: "))
    if (notice && ctx.hasUI) ctx.ui.notify(notice, "warning")
    else if (notice) pi.logger.warn(notice)
  }

  const reportedLosses = new Set<string>()
  const observe = async (event: string, payload: JsonObject, ctx: ExtensionContext): Promise<void> => {
    const result = await run(event, payload, ctx.cwd)
    showNotice(ctx, result)
    if (result.aborted) return
    if (result.code !== 0 || result.timedOut || result.truncated || result.invalidUTF8) {
      const loss = ctx.sessionManager.getSessionId() + "\0" + event
      if (reportedLosses.has(loss)) return
      if (reportedLosses.size >= 256) reportedLosses.clear()
      reportedLosses.add(loss)
      pi.logger.warn("Reconc OMP observation failed open", {
        event,
        code: result.code,
        timedOut: result.timedOut,
        truncated: result.truncated,
        error: result.stderr,
      })
    }
  }

  pi.on("session_start", async (_event, ctx) => {
    if (workerTransports.get(ctx.cwd)?.isClosed()) workerTransports.delete(ctx.cwd)
    await observe("omp-session-start", sessionPayload(ctx, "session_start"), ctx)
  })

  pi.on("input", async (event, ctx) => {
    await observe("omp-user-prompt-submit", sessionPayload(ctx, "input", {
      prompt: event.text,
      input_source: event.source,
    }), ctx)
  })

  pi.on("tool_call", async (event, ctx) => {
    const route = "omp-pre-tool-use"
    const result = await run(route, toolPayload(ctx, event, "tool_call"), ctx.cwd)
    return toolDecision(route, result)
  })

  pi.on("user_bash", async (event: UserBashEvent, ctx: ExtensionContext): Promise<UserBashEventResult | undefined> => {
    const route = "omp-user-bash"
    const result = await run(route, sessionPayload(ctx, "user_bash", {
      tool_name: "bash",
      tool_input: { command: event.command },
      user_bash_cwd: event.cwd,
      exclude_from_context: event.excludeFromContext,
    }), ctx.cwd)
    const decision = toolDecision(route, result)
    if (!decision?.block) return undefined
    return {
      result: {
        output: decision.reason || "Reconc blocked this OMP shell command",
        exitCode: 2,
        cancelled: false,
        truncated: false,
      },
    }
  })

  // Observation only: Reconc cannot decide Python source, but an execution
  // surface that stays invisible would make the user_bash gate look wider than
  // it is.
  pi.on("user_python", async (event: UserPythonEvent, ctx: ExtensionContext) => {
    await observe("omp-user-python", sessionPayload(ctx, "user_python", {
      user_python_cwd: event.cwd,
      exclude_from_context: event.excludeFromContext,
      code_bytes: new TextEncoder().encode(event.code).length,
    }), ctx)
  })

  pi.on("tool_approval_requested", async (event, ctx) => {
    await observe("omp-permission-request", sessionPayload(ctx, "tool_approval_requested", {
      session_id: event.sessionId,
      tool_name: event.toolName,
      tool_call_id: event.toolCallId,
      reason: event.reason,
      approval_mode: event.approvalMode,
    }), ctx)
  })

  pi.on("tool_approval_resolved", async (event, ctx) => {
    await observe("omp-permission-result", sessionPayload(ctx, "tool_approval_resolved", {
      session_id: event.sessionId,
      tool_name: event.toolName,
      tool_call_id: event.toolCallId,
      approved: event.approved,
      reason: event.reason,
    }), ctx)
  })

  // tool_result is middleware: later extensions can still rewrite isError.
  // Its input is the argument set that actually reached the tool. Correlate
  // that input with the final, post-middleware tool_execution_end outcome.
  pi.on("tool_result", (event, ctx) => {
    const key = JSON.stringify([ctx.sessionManager.getSessionId(), event.toolCallId])
    if (pendingResults.has(key)) {
      pendingResults.set(key, null)
      return
    }
    if (pendingResults.size >= 512 || !isRecord(event.input)) return
    pendingResults.set(key, { toolName: event.toolName, input: event.input })
  })

  pi.on("tool_execution_end", async (event, ctx) => {
    const key = JSON.stringify([ctx.sessionManager.getSessionId(), event.toolCallId])
    const pending = pendingResults.get(key)
    pendingResults.delete(key)
    if (!pending || pending.toolName !== event.toolName || !isRecord(event.result) || !Array.isArray(event.result.content)) return
    const route = event.isError ? "omp-post-tool-use-failure" : "omp-post-tool-use"
    const result = event.result
    const details = isRecord(result.details) ? result.details : {}
    const asyncDetails = isRecord(details.async) ? details.async : {}
    const pendingBash = event.toolName === "bash" && asyncDetails.state === "running"
    const exitCode = event.toolName === "bash" && typeof details.exitCode === "number"
      ? details.exitCode
      : event.toolName === "bash" && !event.isError && !pendingBash ? 0 : undefined
    const content = Array.isArray(result.content) ? result.content : []
    const errorText = event.isError
      ? content.map((item: unknown) => isRecord(item) && item.type === "text" && typeof item.text === "string" ? item.text : "").filter(Boolean).join("\n") || "OMP tool execution failed"
      : ""
    await observe(route, sessionPayload(ctx, "tool_execution_end", {
      tool_name: event.toolName,
      tool_input: pending.input,
      tool_call_id: event.toolCallId,
      is_error: event.isError,
      error: errorText,
      tool_response: {
        content,
        details: result.details,
        success: !event.isError,
        ...(exitCode === undefined ? {} : { exit_code: exitCode }),
        ...(errorText === "" ? {} : { error: errorText }),
      },
    }), ctx)
  })

  pi.on("session_stop", async (event, ctx) => {
    const route = "omp-stop"
    const result = await run(route, sessionPayload(ctx, "session_stop", {
      session_id: event.session_id,
      session_file: event.session_file,
      turn_id: event.turn_id,
      stop_hook_active: event.stop_hook_active,
    }), ctx.cwd, event.signal)
    if (result.code === 0) showNotice(ctx, result)
    return stopDecision(route, result)
  })

  pi.on("session_before_compact", async (event, ctx) => {
    await observe("omp-pre-compaction", sessionPayload(ctx, "session_before_compact", {
      branch_entry_count: event.branchEntries.length,
      has_custom_instructions: typeof event.customInstructions === "string" && event.customInstructions.length > 0,
    }), ctx)
  })

  pi.on("session_compact", async (event, ctx) => {
    await observe("omp-post-compaction", sessionPayload(ctx, "session_compact", {
      from_extension: event.fromExtension,
    }), ctx)
  })

  pi.on("session_shutdown", async (_event, ctx) => {
    await observe("omp-session-end", sessionPayload(ctx, "session_shutdown"), ctx)
    pendingResults.clear()
    await closeWorkerTransports()
  })
}
