package agentsession

import (
	"bytes"
	"encoding/json"
	"fmt"
	goruntime "runtime"
	"strings"
)

var gitHubCopilotNativeEvents = newNativeEventRegistry(
	nativeEventBinding{route: "copilot-session-start", primary: "SessionStart"},
	nativeEventBinding{route: "copilot-user-prompt-submit", primary: "UserPromptSubmit"},
	nativeEventBinding{route: "copilot-pre-tool-use", primary: "PreToolUse"},
	nativeEventBinding{route: "copilot-permission-request", primary: "PermissionRequest"},
	nativeEventBinding{route: "copilot-post-tool-use", primary: "PostToolUse"},
	nativeEventBinding{route: "copilot-post-tool-use-failure", primary: "PostToolUseFailure"},
	nativeEventBinding{route: "copilot-stop", primary: "Stop"},
	nativeEventBinding{route: "copilot-session-end", primary: "SessionEnd"},
	nativeEventBinding{route: "copilot-notification", primary: "Notification"},
	nativeEventBinding{route: "copilot-subagent-start", primary: "subagentStart", alternate: "SubagentStart", allowMissing: true},
	nativeEventBinding{route: "copilot-subagent-stop", primary: "SubagentStop"},
	nativeEventBinding{route: "copilot-pre-compaction", primary: "PreCompact"},
)

var gitHubCopilotJSONDiagnostics = singleJSONDiagnostics{
	decodePrefix:   "GitHub Copilot payload is not valid JSON",
	multipleValues: "GitHub Copilot payload contains multiple JSON values",
	trailingPrefix: "GitHub Copilot payload has trailing data",
}

// NormalizeGitHubCopilotPayload converts GitHub Copilot's documented hook
// envelopes into Reconc's platform-neutral session payload. Reconc generates
// PascalCase compatibility events wherever GitHub documents them, while the
// subagentStart event remains camelCase because GitHub exposes no compatible
// PascalCase payload for that event.
func NormalizeGitHubCopilotPayload(event string, payloadBytes []byte, repoRoot string) ([]byte, error) {
	if len(bytes.TrimSpace(payloadBytes)) == 0 {
		return nil, fmt.Errorf("GitHub Copilot payload is empty")
	}
	if err := checkJSONDepth(payloadBytes, MaxJSONDepth); err != nil {
		return nil, err
	}
	var raw map[string]interface{}
	if err := decodeSingleJSONValue(payloadBytes, &raw, true, gitHubCopilotJSONDiagnostics); err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, fmt.Errorf("GitHub Copilot payload must be a JSON object")
	}
	if err := validateGitHubCopilotEvent(event, raw); err != nil {
		return nil, err
	}
	if err := validateGitHubCopilotWorkspace(raw, repoRoot); err != nil {
		return nil, err
	}

	sessionID := cursorFirstString(raw, "session_id", "sessionId")
	if sessionID == "" {
		return nil, fmt.Errorf("GitHub Copilot payload must include a non-empty session_id")
	}
	out := cloneObject(raw)
	delete(out, "reconc_mcp")
	out["session_id"] = sessionID
	out["reconc_runtime"] = "github-copilot"
	out["copilot_event"] = event
	if prompt := cursorFirstString(raw, "prompt", "initial_prompt", "initialPrompt"); prompt != "" {
		out["prompt"] = prompt
	}
	if toolName := normalizeGitHubCopilotToolName(cursorFirstString(raw, "tool_name", "toolName")); toolName != "" {
		out["tool_name"] = toolName
	}
	toolInput, hasToolInput := firstGitHubCopilotValue(raw, "tool_input", "toolArgs")
	if text, isText := toolInput.(string); isText && strings.HasPrefix(strings.TrimSpace(text), "{") {
		var object map[string]interface{}
		if json.Unmarshal([]byte(text), &object) == nil && object != nil {
			toolInput = object
		}
	}
	// The Claude compatible payload calls apply_patch an Edit.
	if input, isPatch := patchCommandInput(toolInput); isPatch && (out["tool_name"] == "Edit" || out["tool_name"] == "apply_patch") {
		out["tool_name"], toolInput = "apply_patch", input
	}
	if hasToolInput {
		if event == "copilot-pre-tool-use" || event == "copilot-permission-request" {
			normalized, err := githubCopilotGuardedToolInput(cursorFirstString(out, "tool_name"), toolInput)
			if err != nil {
				return nil, fmt.Errorf("GitHub Copilot %s: %w", event, err)
			}
			out["tool_input"] = normalized
		} else {
			out["tool_input"] = githubCopilotObject(toolInput)
		}
	}
	if result, ok := firstGitHubCopilotValue(raw, "tool_result", "toolResult"); ok {
		out["tool_response"] = githubCopilotObject(result)
	}
	if errText := githubCopilotError(raw["error"]); errText != "" {
		out["error"] = errText
	}
	if value, present := firstGitHubCopilotValue(raw, "stop_hook_active", "stopHookActive"); present {
		active, ok := value.(bool)
		if !ok {
			return nil, fmt.Errorf("GitHub Copilot stop_hook_active must be a JSON boolean")
		}
		out["stop_hook_active"] = active
	}

	if event == "copilot-pre-tool-use" || event == "copilot-permission-request" {
		if cursorFirstString(out, "tool_name") == "" {
			return nil, fmt.Errorf("GitHub Copilot %s payload must include tool_name", event)
		}
		if _, ok := out["tool_input"].(map[string]interface{}); !ok {
			return nil, fmt.Errorf("GitHub Copilot %s tool_input must be a JSON object", event)
		}
	}
	body, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("GitHub Copilot payload normalize: %w", err)
	}
	return body, nil
}

// PayloadLooksLikeGitHubCopilot identifies a GitHub Copilot hook input. Copilot
// also runs the repository's .claude/settings.json and settings.local.json
// hooks; every Copilot input, camelCase or VS Code compatible, carries a
// top-level timestamp that Claude Code inputs never do, so the CLI can leave
// those duplicates to the first-class Copilot hook when it is installed.
func PayloadLooksLikeGitHubCopilot(payloadBytes []byte) bool {
	if len(bytes.TrimSpace(payloadBytes)) == 0 || !bytes.Contains(payloadBytes, []byte(`"timestamp"`)) {
		return false
	}
	var raw map[string]interface{}
	if json.Unmarshal(payloadBytes, &raw) != nil {
		return false
	}
	return copilotShapedObject(raw)
}

func copilotShapedObject(raw map[string]interface{}) bool {
	switch stamp := raw["timestamp"].(type) {
	case string:
		if stamp == "" {
			return false
		}
	case float64, json.Number:
	default:
		return false
	}
	return cursorFirstString(raw, "session_id", "sessionId") != ""
}

// copilotShellRunsPowerShell is true where GitHub Copilot's shell tool is
// `powershell`. Its Claude-compatible PascalCase payloads report that tool
// with the Claude name `Bash`, so the dialect follows the platform.
var copilotShellRunsPowerShell = goruntime.GOOS == "windows"

// copilotShellToolName names the dialect of a Copilot shell call: the runtime
// name `powershell`, or the Claude name `Bash` where Copilot's shell is
// PowerShell, is a PowerShell command.
func copilotShellToolName(toolName string, raw map[string]interface{}) string {
	if toolName == "Bash" && copilotShellRunsPowerShell && copilotShapedObject(raw) {
		return "PowerShell"
	}
	return toolName
}

// AdaptGitHubCopilotResult translates Reconc's neutral control responses into
// the exact GitHub Copilot command-hook output contracts. Empty success output
// deliberately leaves Copilot's normal permission flow intact.
func AdaptGitHubCopilotResult(event string, result Result) Result {
	switch event {
	case "copilot-pre-tool-use":
		if result.ExitCode == 0 && result.Err == nil {
			result.Stdout = ""
			return result
		}
		return resultWithHookJSON(Result{ExitCode: 0, Err: result.Err}, map[string]string{
			"permissionDecision":       "deny",
			"permissionDecisionReason": resultReason(result, "Reconc runtime returned no diagnostic"),
		})
	case "copilot-permission-request":
		return adaptGitHubCopilotPermissionResult(result)
	case "copilot-post-tool-use-failure":
		return adaptGitHubCopilotPostFailureResult(result)
	case "copilot-stop", "copilot-subagent-stop":
		return adaptGitHubCopilotStopResult(result)
	default:
		return result
	}
}

func validateGitHubCopilotEvent(event string, raw map[string]interface{}) error {
	binding, supported := gitHubCopilotNativeEvents.lookup(event)
	if !supported {
		return fmt.Errorf("unsupported GitHub Copilot hook route %q", event)
	}
	native := cursorFirstString(raw, "hook_event_name", "hookEventName")
	if native == "" && binding.allowMissing {
		return nil
	}
	if native == "" {
		return fmt.Errorf("GitHub Copilot payload must include hook_event_name")
	}
	if native == binding.primary || binding.alternate != "" && native == binding.alternate {
		return nil
	}
	return fmt.Errorf("GitHub Copilot payload hook_event_name %q does not match route %q", native, event)
}

func validateGitHubCopilotWorkspace(raw map[string]interface{}, repoRoot string) error {
	return validateHookPayloadCWD(cursorFirstString(raw, "cwd"), repoRoot, "GitHub Copilot")
}

func normalizeGitHubCopilotToolName(name string) string {
	trimmed := strings.TrimSpace(name)
	switch strings.ToLower(trimmed) {
	case "bash":
		return "Bash"
	case "powershell":
		return "PowerShell"
	case "view":
		return "Read"
	case "create":
		return "Write"
	case "apply_patch":
		return "apply_patch"
	case "edit", "str_replace_editor":
		return "Edit"
	default:
		return trimmed
	}
}

func firstGitHubCopilotValue(raw map[string]interface{}, keys ...string) (interface{}, bool) {
	for _, key := range keys {
		if value, ok := raw[key]; ok {
			return value, true
		}
	}
	return nil, false
}

func githubCopilotObject(value interface{}) map[string]interface{} {
	if object, ok := value.(map[string]interface{}); ok {
		return cloneObject(object)
	}
	return map[string]interface{}{"value": value}
}

func githubCopilotGuardedToolInput(toolName string, value interface{}) (map[string]interface{}, error) {
	if object, ok := value.(map[string]interface{}); ok {
		return cloneObject(object), nil
	}
	if encoded, ok := value.(string); ok {
		var object map[string]interface{}
		if json.Unmarshal([]byte(encoded), &object) == nil && object != nil {
			return cloneObject(object), nil
		}
		if toolName == "Bash" && strings.TrimSpace(encoded) != "" {
			return map[string]interface{}{"command": encoded}, nil
		}
	}
	return nil, fmt.Errorf("guarded %s tool_input cannot be evaluated safely", toolName)
}

func githubCopilotError(value interface{}) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case map[string]interface{}:
		return cursorFirstString(typed, "message", "name")
	default:
		return ""
	}
}

func adaptGitHubCopilotPermissionResult(result Result) Result {
	if result.ExitCode != 0 || result.Err != nil {
		return resultWithHookJSON(Result{ExitCode: 0, Err: result.Err}, map[string]string{"behavior": "deny", "message": resultReason(result, "Reconc runtime returned no diagnostic")})
	}
	var envelope map[string]interface{}
	if strings.TrimSpace(result.Stdout) == "" || json.Unmarshal([]byte(result.Stdout), &envelope) != nil {
		result.Stdout = ""
		return result
	}
	hookOutput, _ := envelope["hookSpecificOutput"].(map[string]interface{})
	decision, _ := hookOutput["decision"].(map[string]interface{})
	if strings.TrimSpace(cursorFirstString(decision, "behavior")) != "deny" {
		result.Stdout = ""
		return result
	}
	message := boundHostReason(cursorFirstString(decision, "message"))
	if message == "" {
		message = "Reconc denied this GitHub Copilot permission request."
	}
	return resultWithHookJSON(Result{ExitCode: 0, Stderr: result.Stderr, Err: result.Err}, map[string]string{"behavior": "deny", "message": message})
}

func adaptGitHubCopilotPostFailureResult(result Result) Result {
	var envelope map[string]interface{}
	if strings.TrimSpace(result.Stdout) == "" || json.Unmarshal([]byte(result.Stdout), &envelope) != nil {
		result.ExitCode = 0
		result.Stdout = ""
		return result
	}
	hookOutput, _ := envelope["hookSpecificOutput"].(map[string]interface{})
	context := cursorFirstString(hookOutput, "additionalContext")
	if context == "" {
		result.ExitCode = 0
		result.Stdout = ""
		return result
	}
	return resultWithHookJSON(Result{ExitCode: 0, Stderr: result.Stderr, Err: result.Err}, map[string]string{"additionalContext": boundHostReason(context)})
}

func adaptGitHubCopilotStopResult(result Result) Result {
	if result.ExitCode != 0 || result.Err != nil {
		return resultWithHookJSON(Result{ExitCode: 0, Err: result.Err}, map[string]string{
			"decision": "block",
			"reason":   boundHostReason("Reconc could not evaluate this GitHub Copilot stop: " + resultReason(result, "Reconc runtime returned no diagnostic")),
		})
	}
	stdout := strings.TrimSpace(result.Stdout)
	if stdout == "" {
		return Result{ExitCode: 0, Stderr: result.Stderr}
	}
	var decision struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if json.Unmarshal([]byte(stdout), &decision) != nil || decision.Decision != "block" || strings.TrimSpace(decision.Reason) == "" {
		return gitHubCopilotStopBlockResult("Reconc produced an invalid non-empty GitHub Copilot stop decision")
	}
	return resultWithHookJSON(Result{ExitCode: 0, Stderr: result.Stderr, Err: result.Err}, map[string]string{"decision": "block", "reason": boundHostReason(decision.Reason)})
}

func gitHubCopilotStopBlockResult(reason string) Result {
	return resultWithHookJSON(Result{ExitCode: 0}, map[string]string{"decision": "block", "reason": boundHostReason(reason)})
}
