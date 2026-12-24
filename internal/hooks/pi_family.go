package hooks

import "strings"

// piFamilyExtension builds the extension of a host with Pi's extension API.
// Types, the one-shot runner, the worker client, and the payload helpers are
// the same for each of them; only the name the messages carry differs.
func piFamilyExtension(kind, host, template string) (string, error) {
	routeBudgets, err := bunRouteBudgets(kind)
	if err != nil {
		return "", err
	}
	client := strings.NewReplacer(
		"__HOST__", host,
		"__ROUTE_BUDGETS__", routeBudgets,
		"__HOOK_CLIENT__", hookClientSource,
	).Replace(piFamilyClientSource)
	return strings.Replace(template, "__SHARED_CLIENT__", client, 1), nil
}

const piFamilyClientSource = `__HOOK_CLIENT__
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

const routeBudgets: Record<string, RouteBudget> = __ROUTE_BUDGETS__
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
    return result.stderr || "Reconc stopped before it judged this __HOST__ event"
  }
  if (result.timedOut && budget.timeoutPolicy === "block") return "Reconc timed out while evaluating this __HOST__ event"
  if ((result.invalidUTF8 || result.truncated) && budget.errorPolicy === "block") return "Reconc returned an invalid or oversized __HOST__ response"
  if (result.code !== 0 && budget.errorPolicy === "block") {
    return result.stderr || result.stdout || "Reconc could not evaluate this __HOST__ event"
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
`
