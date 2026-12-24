package hooks

func generatePi() (*Artifact, error) {
	content, err := piFamilyExtension(KindPi, "Pi", piExtensionTemplate)
	if err != nil {
		return nil, err
	}
	return &Artifact{Kind: KindPi, TargetPath: PiExtensionPath, Content: content}, nil
}

const piExtensionTemplate = `// Managed by reconc. Project-local Pi policy extension.
// Policy, evidence, and continuation decisions stay in Reconc's Go runtime.

import type {
  ExtensionAPI,
  ExtensionContext,
  ToolCallEvent,
  ToolCallEventResult,
  ToolResultEvent,
  UserBashEventResult,
} from "@earendil-works/pi-coding-agent"

__SHARED_CLIENT__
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
`
