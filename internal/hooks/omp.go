package hooks

func generateOMP() (*Artifact, error) {
	content, err := piFamilyExtension(KindOMP, "OMP", ompExtensionTemplate)
	if err != nil {
		return nil, err
	}
	return &Artifact{Kind: KindOMP, TargetPath: OMPExtensionPath, Content: content}, nil
}

const ompExtensionTemplate = `// Managed by reconc. Project-local Oh My Pi policy extension.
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

__SHARED_CLIENT__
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
    const created = createReconcWorkerTransport(
      repo,
      (event: string) => commandFor(repo, event),
      (event: string, payload: JsonObject, signal?: AbortSignal, timeout?: number) => runOneShot(event, payload, repo, signal, timeout),
      "OMP canceled the Reconc hook",
    )
    workerTransports.set(repo, created)
    return created
  }
  const run = (event: string, payload: JsonObject, repo: string, signal?: AbortSignal): Promise<RunResult> =>
    workerTransport(repo).run(event, payload, signal)
  const closeWorkerTransports = async (): Promise<void> => {
    // Closed entries stay: a late event must not start another worker.
    await Promise.all([...workerTransports.values()].map((transport) => transport.close()))
  }

  const reportedLosses = new Set<string>()
  const observe = async (event: string, payload: JsonObject, ctx: ExtensionContext): Promise<void> => {
    const result = await run(event, payload, ctx.cwd)
    const notice = result.stderr.split("\n").find((line) => line.startsWith("Reconc: "))
    if (notice && ctx.hasUI) ctx.ui.notify(notice, "warning")
    else if (notice) pi.logger.warn(notice)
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
`
