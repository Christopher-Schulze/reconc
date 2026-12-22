package hooks

// FailureDecision returns the JSON document that makes the host of route deny
// or block when Reconc cannot decide, or nil when that host reads the block
// from exit code 2. The runtime and the generated wrapper share it, so a
// missing binary and a failed evaluation stop the same actions.
func FailureDecision(route RuntimeRoute, reason string) map[string]any {
	stop := isStopEvent(route.Event)
	// Cursor ends the loop on any stop output but a followup, so a failed
	// subagent stop keeps the agent working although its route allows it.
	if route.ErrorPolicy != FailureBlock && !(route.PlatformKind == KindCursor && stop) {
		return nil
	}
	switch route.PlatformKind {
	case KindCursor:
		if stop {
			return map[string]any{"followup_message": reason}
		}
		return map[string]any{"permission": "deny", "user_message": reason, "agent_message": reason}
	case KindGitHubCopilot:
		switch {
		case route.Event == EventPermissionRequest:
			return map[string]any{"behavior": "deny", "message": reason}
		case stop:
			return map[string]any{"decision": "block", "reason": reason}
		default:
			return map[string]any{"permissionDecision": "deny", "permissionDecisionReason": reason}
		}
	case KindGrok:
		if stop {
			return map[string]any{"decision": "block", "reason": reason}
		}
		return map[string]any{"decision": "deny", "reason": reason}
	case KindAntigravity:
		// Antigravity runs the tool after any failed hook, whatever its code.
		if stop {
			return map[string]any{"decision": "continue", "reason": reason}
		}
		return map[string]any{"decision": "deny", "reason": reason}
	case KindClaudeCode, KindCodex:
		if route.Event == EventPermissionRequest {
			return map[string]any{"hookSpecificOutput": map[string]any{
				"hookEventName": "PermissionRequest",
				"decision":      map[string]any{"behavior": "deny", "message": reason},
			}}
		}
	}
	return nil
}

func isStopEvent(event Event) bool {
	return event == EventStop || event == EventSubagentStop
}
