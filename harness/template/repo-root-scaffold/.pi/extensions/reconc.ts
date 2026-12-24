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

interface CombinedOutput {
  stdout: string
  stderr: string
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

const boundedText = (value: unknown, limit: number): string => {
  const bytes = new TextEncoder().encode(String(value))
  let end = Math.min(bytes.length, Math.max(0, limit))
  while (end > 0) {
    try {
      return new TextDecoder("utf-8", { fatal: true }).decode(bytes.slice(0, end))
    } catch {
      end -= 1
    }
  }
  return ""
}

const readCombined = async (
  stdout: ReadableStream<Uint8Array>,
  stderr: ReadableStream<Uint8Array>,
  limit: number,
  signal: AbortSignal,
): Promise<CombinedOutput> => {
  let remaining = Math.max(0, limit)
  let truncated = false
  const drain = async (stream: ReadableStream<Uint8Array>): Promise<Uint8Array> => {
    const chunks: Uint8Array[] = []
    const reader = stream.getReader()
    while (true) {
      const result = await new Promise<ReadableStreamReadResult<Uint8Array>>((resolve, reject) => {
        const stop = (): void => {
          void reader.cancel()
          resolve({ done: true, value: undefined })
        }
        signal.addEventListener("abort", stop, { once: true })
        reader.read().then(
          (value) => {
            signal.removeEventListener("abort", stop)
            resolve(value)
          },
          (error: unknown) => {
            signal.removeEventListener("abort", stop)
            reject(error)
          },
        )
      })
      if (result.done) break
      const bytes = result.value
      const keep = Math.min(remaining, bytes.length)
      if (keep > 0) {
        chunks.push(bytes.slice(0, keep))
        remaining -= keep
      }
      if (keep < bytes.length) truncated = true
    }
    const size = chunks.reduce((total, chunk) => total + chunk.length, 0)
    const joined = new Uint8Array(size)
    let offset = 0
    for (const chunk of chunks) {
      joined.set(chunk, offset)
      offset += chunk.length
    }
    return joined
  }

  const [stdoutBytes, stderrBytes] = await Promise.all([drain(stdout), drain(stderr)])
  try {
    return {
      stdout: new TextDecoder("utf-8", { fatal: true }).decode(stdoutBytes).trim(),
      stderr: new TextDecoder("utf-8", { fatal: true }).decode(stderrBytes).trim(),
      truncated,
      invalidUTF8: false,
    }
  } catch {
    return {
      stdout: "",
      stderr: boundedText("Reconc emitted invalid UTF-8", limit),
      truncated,
      invalidUTF8: true,
    }
  }
}

const commandFor = async (repo: string, event: string): Promise<string[]> => {
  const wrapper = repo + "/tools/reconc/bin/hook"
  if (await Bun.file(wrapper).exists()) {
    if (process.platform === "win32") return ["sh", wrapper, event, repo]
    return [wrapper, event, repo]
  }
  for (const binary of [repo + "/.build/bin/reconc", repo + "/reconc"]) {
    if (await Bun.file(binary).exists()) {
      if (event === "__worker_v1__") return [binary, "hook", "worker"]
      return [binary, "hook", "runtime", event, repo]
    }
  }
  if (event === "__worker_v1__") return ["reconc", "hook", "worker"]
  return ["reconc", "hook", "runtime", event, repo]
}

const runOneShot = async (
  event: string,
  payload: JsonObject,
  repo: string,
  signal?: AbortSignal,
  timeoutOverride?: number,
): Promise<RunResult> => {
  const budget = routeBudgets[event] ?? defaultBudget
  const outputAbort = new AbortController()
  let timedOut = false
  let aborted = signal?.aborted === true
  let timeoutID: ReturnType<typeof setTimeout> | undefined
  let kill: (() => void) | undefined
  const abort = (): void => {
    aborted = true
    outputAbort.abort()
    kill?.()
  }
  if (aborted) {
    return { code: 1, stdout: "", stderr: "Pi canceled the Reconc hook", timedOut, aborted, truncated: false, invalidUTF8: false }
  }
  signal?.addEventListener("abort", abort, { once: true })
  try {
    const command = await commandFor(repo, event)
    if (aborted) {
      return { code: 1, stdout: "", stderr: "Pi canceled the Reconc hook", timedOut, aborted, truncated: false, invalidUTF8: false }
    }
    // Bun delivers the payload itself: a hook that exits without reading it
    // keeps its own exit code and output instead of a broken-pipe error.
    const proc = Bun.spawn(command, {
      cwd: repo,
      stdin: new TextEncoder().encode(JSON.stringify(payload)),
      stdout: "pipe",
      stderr: "pipe",
      killSignal: "SIGKILL",
    })
    kill = (): void => {
      killReconcProcessTree(proc)
    }
    if (aborted) {
      outputAbort.abort()
      kill()
      const code = await proc.exited
      return { code, stdout: "", stderr: "Pi canceled the Reconc hook", timedOut, aborted, truncated: false, invalidUTF8: false }
    }
    timeoutID = setTimeout(() => {
      timedOut = true
      outputAbort.abort()
      kill?.()
    }, timeoutOverride ?? budget.timeoutMilliseconds)
    const [code, output] = await Promise.all([
      proc.exited,
      readCombined(proc.stdout, proc.stderr, budget.maxOutputBytes, outputAbort.signal),
    ])
    return { code, stdout: output.stdout, stderr: output.stderr, timedOut, aborted, truncated: output.truncated, invalidUTF8: output.invalidUTF8 }
  } catch (error: unknown) {
    outputAbort.abort()
    kill?.()
    return {
      code: 1,
      stdout: "",
      stderr: boundedText(error, budget.maxOutputBytes),
      timedOut,
      aborted,
      truncated: false,
      invalidUTF8: false,
    }
  } finally {
    if (timeoutID !== undefined) clearTimeout(timeoutID)
    signal?.removeEventListener("abort", abort)
  }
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
  const created = createReconcWorkerTransport(
    repo,
    (event: string) => commandFor(repo, event),
    (event: string, payload: JsonObject, signal?: AbortSignal, timeout?: number) => runOneShot(event, payload, repo, signal, timeout),
    "Pi canceled the Reconc hook",
  )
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
