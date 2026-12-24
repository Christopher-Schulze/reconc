package agentsession

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"reconc.dev/reconc/internal/policy"
)

var piNativeEvents = newNativeEventRegistry(
	nativeEventBinding{route: "pi-session-start", primary: "session_start"},
	nativeEventBinding{route: "pi-user-prompt-submit", primary: "input"},
	nativeEventBinding{route: "pi-pre-tool-use", primary: "tool_call"},
	nativeEventBinding{route: "pi-user-bash", primary: "user_bash"},
	nativeEventBinding{route: "pi-post-tool-use", primary: "tool_result"},
	nativeEventBinding{route: "pi-post-tool-use-failure", primary: "tool_result"},
	nativeEventBinding{route: "pi-stop", primary: "agent_settled"},
	nativeEventBinding{route: "pi-before-settle", primary: "agent_before_settle"},
	nativeEventBinding{route: "pi-continuation-requested", primary: "agent_settled"},
	nativeEventBinding{route: "pi-continuation-failed", primary: "agent_settled"},
	nativeEventBinding{route: "pi-continuation-suppressed", primary: "agent_settled"},
	nativeEventBinding{route: "pi-session-end", primary: "session_shutdown"},
	nativeEventBinding{route: "pi-pre-compaction", primary: "session_before_compact"},
	nativeEventBinding{route: "pi-post-compaction", primary: "session_compact"},
)

var piJSONDiagnostics = singleJSONDiagnostics{
	decodePrefix:   "decode Pi payload",
	multipleValues: "multiple JSON values in Pi payload",
	trailingPrefix: "trailing data in Pi payload",
}

type piPayload struct {
	HookEventName      string          `json:"hook_event_name"`
	SessionID          string          `json:"session_id"`
	SessionFile        string          `json:"session_file"`
	CWD                string          `json:"cwd"`
	Prompt             string          `json:"prompt"`
	ToolName           string          `json:"tool_name"`
	ToolInput          json.RawMessage `json:"tool_input"`
	ToolResponse       json.RawMessage `json:"tool_response"`
	ToolCallID         string          `json:"tool_call_id"`
	Error              string          `json:"error"`
	IsError            *bool           `json:"is_error"`
	StopHookActive     *bool           `json:"stop_hook_active"`
	InputSource        string          `json:"input_source"`
	StreamingBehavior  string          `json:"streaming_behavior"`
	Reason             string          `json:"reason"`
	PreviousSession    string          `json:"previous_session_file"`
	TargetSession      string          `json:"target_session_file"`
	WillRetry          *bool           `json:"will_retry"`
	FromExtension      *bool           `json:"from_extension"`
	UserBashCWD        string          `json:"user_bash_cwd"`
	ExcludeFromContext *bool           `json:"exclude_from_context"`
	Continuation       string          `json:"continuation_delivery"`
}

type piNormalizedPayload struct {
	SessionID          string                 `json:"session_id"`
	CWD                string                 `json:"cwd,omitempty"`
	SessionFile        string                 `json:"session_file,omitempty"`
	Prompt             string                 `json:"prompt,omitempty"`
	ToolName           string                 `json:"tool_name,omitempty"`
	ToolInput          json.RawMessage        `json:"tool_input,omitempty"`
	ToolResponse       json.RawMessage        `json:"tool_response,omitempty"`
	ToolUseID          string                 `json:"tool_use_id,omitempty"`
	Error              string                 `json:"error,omitempty"`
	StopHookActive     *bool                  `json:"stop_hook_active,omitempty"`
	StrictContinuation bool                   `json:"strict_continuation,omitempty"`
	ReconcRuntime      string                 `json:"reconc_runtime"`
	PiEvent            string                 `json:"pi_event"`
	PiInputSource      string                 `json:"pi_input_source,omitempty"`
	PiReason           string                 `json:"pi_reason,omitempty"`
	PiContinuation     string                 `json:"pi_continuation_delivery,omitempty"`
	MCP                *normalizedMCPEnvelope `json:"reconc_mcp,omitempty"`
}

// NormalizePiPayload validates the generated Pi extension envelope and
// converts it to the platform-neutral session payload. Session identity and
// cwd come from Pi's ExtensionContext, not model-controlled tool input.
func NormalizePiPayload(event string, payloadBytes []byte, repoRoot string) ([]byte, error) {
	binding, supported := piNativeEvents.lookup(event)
	if !supported {
		return nil, fmt.Errorf("unsupported Pi hook route %q", event)
	}
	if len(bytes.TrimSpace(payloadBytes)) == 0 {
		return nil, errors.New("empty Pi payload")
	}
	if err := checkJSONDepth(payloadBytes, MaxJSONDepth); err != nil {
		return nil, err
	}

	var raw piPayload
	if err := decodeSingleJSONValue(payloadBytes, &raw, false, piJSONDiagnostics); err != nil {
		return nil, err
	}
	if raw.HookEventName != binding.primary {
		return nil, fmt.Errorf("hook_event_name %q in Pi payload does not match route %q", raw.HookEventName, event)
	}
	if strings.TrimSpace(raw.SessionID) == "" {
		return nil, errors.New("missing non-empty session_id in Pi payload")
	}
	if err := validateHookPayloadCWD(raw.CWD, repoRoot, "Pi"); err != nil {
		return nil, err
	}
	if err := validatePiEventPayload(event, raw, repoRoot); err != nil {
		return nil, err
	}

	input, err := hostPathInput(raw.ToolInput, piHostPath)
	if err != nil {
		return nil, fmt.Errorf("normalize Pi payload: %w", err)
	}
	directory := raw.CWD
	if event == "pi-user-bash" {
		directory = raw.UserBashCWD
	}
	normalized := piNormalizedPayload{
		SessionID:      strings.TrimSpace(raw.SessionID),
		CWD:            directory,
		SessionFile:    strings.TrimSpace(raw.SessionFile),
		Prompt:         strings.TrimSpace(raw.Prompt),
		ToolName:       normalizePiOMPToolName(raw.ToolName),
		ToolInput:      input,
		ToolResponse:   raw.ToolResponse,
		ToolUseID:      strings.TrimSpace(raw.ToolCallID),
		Error:          strings.TrimSpace(raw.Error),
		StopHookActive: raw.StopHookActive,
		ReconcRuntime:  "pi",
		PiEvent:        event,
		PiInputSource:  strings.TrimSpace(raw.InputSource),
		PiReason:       strings.TrimSpace(raw.Reason),
		PiContinuation: strings.TrimSpace(raw.Continuation),
	}
	if piToolEvent(event) {
		normalized.MCP = newNativeMCPEnvelope(policy.MCPPlatformPi, raw.ToolName, raw.ToolInput, event, "pi-post-tool-use", "pi-post-tool-use-failure")
	}
	body, err := json.Marshal(normalized)
	if err != nil {
		return nil, fmt.Errorf("normalize Pi payload: %w", err)
	}
	return body, nil
}

func validatePiEventPayload(event string, raw piPayload, repoRoot string) error {
	if piToolEvent(event) {
		if strings.TrimSpace(raw.ToolName) == "" {
			return fmt.Errorf("missing tool_name in Pi %s payload", raw.HookEventName)
		}
		if event != "pi-user-bash" && strings.TrimSpace(raw.ToolCallID) == "" {
			return fmt.Errorf("missing tool_call_id in Pi %s payload", raw.HookEventName)
		}
		if !jsonObject(raw.ToolInput) {
			return fmt.Errorf("tool_input in Pi %s payload must be a JSON object", raw.HookEventName)
		}
	}
	switch event {
	case "pi-post-tool-use", "pi-post-tool-use-failure":
		if raw.IsError == nil {
			return errors.New("missing is_error in Pi tool_result payload")
		}
		wantError := event == "pi-post-tool-use-failure"
		if *raw.IsError != wantError {
			return fmt.Errorf("is_error=%t in Pi payload does not match route %q", *raw.IsError, event)
		}
		if !jsonObject(raw.ToolResponse) {
			return errors.New("tool_response in Pi tool_result payload must be a JSON object")
		}
	case "pi-user-bash":
		if !strings.EqualFold(strings.TrimSpace(raw.ToolName), "bash") {
			return errors.New("pi user_bash payload must use the bash tool identity")
		}
		if raw.ExcludeFromContext == nil {
			return errors.New("missing exclude_from_context in Pi user_bash payload")
		}
		if err := validateHookPayloadCWD(raw.UserBashCWD, repoRoot, "Pi user_bash"); err != nil {
			return err
		}
	case "pi-stop", "pi-before-settle":
		if raw.StopHookActive == nil || *raw.StopHookActive {
			return fmt.Errorf("pi %s payload must declare stop_hook_active=false", raw.HookEventName)
		}
	case "pi-continuation-requested", "pi-continuation-failed", "pi-continuation-suppressed":
		want := strings.TrimPrefix(event, "pi-continuation-")
		if raw.Continuation != want {
			return fmt.Errorf("continuation_delivery %q in Pi payload does not match route %q", raw.Continuation, event)
		}
	case "pi-session-start":
		if !oneOf(raw.Reason, "startup", "reload", "new", "resume", "fork") {
			return fmt.Errorf("invalid Pi session_start reason %q", raw.Reason)
		}
	case "pi-session-end":
		if !oneOf(raw.Reason, "quit", "reload", "new", "resume", "fork") {
			return fmt.Errorf("invalid Pi session_shutdown reason %q", raw.Reason)
		}
	case "pi-pre-compaction", "pi-post-compaction":
		if !oneOf(raw.Reason, "manual", "threshold", "overflow") {
			return fmt.Errorf("invalid Pi compaction reason %q", raw.Reason)
		}
		if raw.WillRetry == nil {
			return errors.New("missing will_retry in Pi compaction payload")
		}
	}
	return nil
}

func piToolEvent(event string) bool {
	switch event {
	case "pi-pre-tool-use", "pi-user-bash", "pi-post-tool-use", "pi-post-tool-use-failure":
		return true
	default:
		return false
	}
}

func oneOf(value string, allowed ...string) bool {
	for _, candidate := range allowed {
		if value == candidate {
			return true
		}
	}
	return false
}

// hostPathInput spells the file of a tool input as the host opens it. The raw
// text could name another file to the policy than the one that is written.
func hostPathInput(input json.RawMessage, spell func(string) string) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(input, &fields) != nil {
		return input, nil
	}
	changed := false
	for _, key := range []string{"path", "file_path"} {
		var path string
		if json.Unmarshal(fields[key], &path) != nil || path == "" || spell(path) == path {
			continue
		}
		encoded, err := json.Marshal(spell(path))
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", key, err)
		}
		fields[key], changed = encoded, true
	}
	if !changed {
		return input, nil
	}
	return json.Marshal(fields)
}

// piHostPath drops the "@" of a mentioned file, as Pi does.
func piHostPath(path string) string {
	return expandedHostPath(strings.TrimPrefix(path, "@"))
}

// ompHostPath follows Oh My Pi, which keeps an "@" in front of a plain name and
// drops a colon in front of a path.
func ompHostPath(path string) string {
	if rest, mentioned := strings.CutPrefix(path, "@"); mentioned && (strings.HasPrefix(rest, "~") || filepath.IsAbs(rest) || strings.HasPrefix(rest, "/")) {
		path = rest
	}
	if rest, found := strings.CutPrefix(path, ":"); found && (strings.HasPrefix(rest, ".") || filepath.IsAbs(rest) || strings.HasPrefix(rest, "/")) {
		path = rest
	}
	return expandedHostPath(path)
}

// expandedHostPath resolves the home directory and file URLs, which both hosts
// accept as paths.
func expandedHostPath(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, path[1:])
		}
	}
	if strings.HasPrefix(path, "file://") {
		if location, err := url.Parse(path); err == nil && location.Path != "" {
			return location.Path
		}
	}
	return path
}
