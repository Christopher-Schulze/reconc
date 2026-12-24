package agentsession

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/policy"
)

var dshNativeEvents = newNativeEventRegistry(
	nativeEventBinding{route: "dsh-session-start", primary: "session_start"},
	nativeEventBinding{route: "dsh-pre-tool-use", primary: "tools/pre-execute"},
	nativeEventBinding{route: "dsh-post-tool-use", primary: "tools/result"},
	nativeEventBinding{route: "dsh-post-tool-use-failure", primary: "tools/result"},
	nativeEventBinding{route: "dsh-stop", primary: "agent/turn-stopping"},
)

var dshJSONDiagnostics = singleJSONDiagnostics{
	decodePrefix:   "decode DSH payload",
	multipleValues: "multiple JSON values in DSH payload",
	trailingPrefix: "trailing data in DSH payload",
}

type dshPayload struct {
	HookEventName string `json:"hook_event_name"`
	SessionID     string `json:"session_id"`
	CWD           string `json:"cwd"`
	// WorkingDirectory is the session's current directory, where relative
	// file operations and new processes run; CWD stays the original project.
	WorkingDirectory string          `json:"working_directory,omitempty"`
	ToolName         string          `json:"tool_name"`
	ToolInput        json.RawMessage `json:"tool_input"`
	ToolCallID       string          `json:"tool_call_id"`
	RootCallID       string          `json:"root_call_id"`
	AgentID          string          `json:"agent_id"`
	BashStateful     bool            `json:"bash_stateful,omitempty"`
	IsError          *bool           `json:"is_error"`
	Error            string          `json:"error"`
	Observed         *bool           `json:"result_observed"`
	StopHookActive   *bool           `json:"stop_hook_active"`
}

type dshNormalizedPayload struct {
	SessionID      string                 `json:"session_id"`
	ToolName       string                 `json:"tool_name,omitempty"`
	ToolInput      json.RawMessage        `json:"tool_input,omitempty"`
	ToolUseID      string                 `json:"tool_use_id,omitempty"`
	Error          string                 `json:"error,omitempty"`
	ReconcRuntime  string                 `json:"reconc_runtime"`
	DSHEvent       string                 `json:"dsh_event"`
	DSHCWD         string                 `json:"dsh_cwd"`
	DSHAgentID     string                 `json:"dsh_agent_id,omitempty"`
	DSHRootCallID  string                 `json:"dsh_root_call_id,omitempty"`
	DSHIsError     *bool                  `json:"dsh_is_error,omitempty"`
	DSHObserved    *bool                  `json:"dsh_result_observed,omitempty"`
	StopHookActive *bool                  `json:"stop_hook_active,omitempty"`
	MCP            *normalizedMCPEnvelope `json:"reconc_mcp,omitempty"`
}

// NormalizeDSHPayload validates the generated Cordis extension's typed
// execution envelope. Its post routes are observations of the host's final
// result, never proof that an underlying tool body or shell process succeeded.
func NormalizeDSHPayload(event string, payloadBytes []byte, repoRoot string) ([]byte, error) {
	binding, supported := dshNativeEvents.lookup(event)
	if !supported {
		return nil, fmt.Errorf("unsupported DSH hook route %q", event)
	}
	if len(bytes.TrimSpace(payloadBytes)) == 0 {
		return nil, errors.New("empty DSH payload")
	}
	if err := checkJSONDepth(payloadBytes, MaxJSONDepth); err != nil {
		return nil, err
	}
	var raw dshPayload
	if err := decodeSingleJSONValue(payloadBytes, &raw, false, dshJSONDiagnostics); err != nil {
		return nil, err
	}
	if raw.HookEventName != binding.primary {
		return nil, fmt.Errorf("hook_event_name %q in DSH payload does not match route %q", raw.HookEventName, event)
	}
	if strings.TrimSpace(raw.SessionID) == "" {
		return nil, errors.New("missing non-empty session_id in DSH payload")
	}
	if err := validateHookPayloadCWD(raw.CWD, repoRoot, "DSH"); err != nil {
		return nil, err
	}
	root, err := pathidentity.ResolveExisting(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve DSH repository root: %w", err)
	}
	current, err := pathidentity.ResolveExisting(raw.CWD)
	if err != nil {
		return nil, fmt.Errorf("resolve DSH cwd: %w", err)
	}
	if raw.WorkingDirectory != "" {
		if !filepath.IsAbs(raw.WorkingDirectory) {
			return nil, errors.New("DSH working_directory must be absolute")
		}
		current, err = pathidentity.ResolveExisting(raw.WorkingDirectory)
		if err != nil {
			return nil, fmt.Errorf("resolve DSH working directory: %w", err)
		}
	}
	if event != "dsh-session-start" && event != "dsh-stop" {
		if strings.TrimSpace(raw.ToolName) == "" || strings.TrimSpace(raw.ToolCallID) == "" || strings.TrimSpace(raw.RootCallID) == "" {
			return nil, errors.New("DSH tool event requires name, call ID, and root call ID")
		}
		if !jsonObject(raw.ToolInput) {
			return nil, errors.New("DSH tool_input must be a JSON object")
		}
	}
	if event == "dsh-post-tool-use" || event == "dsh-post-tool-use-failure" {
		if raw.IsError == nil || raw.Observed == nil || !*raw.Observed || *raw.IsError != (event == "dsh-post-tool-use-failure") {
			return nil, errors.New("DSH final result observation does not match its route")
		}
	}
	if event == "dsh-stop" && raw.StopHookActive == nil {
		return nil, errors.New("DSH turn-stopping requires stop_hook_active")
	}
	if event == "dsh-pre-tool-use" {
		if raw.ToolName == "bash" {
			var input struct {
				Workdir *string `json:"workdir"`
			}
			if err := json.Unmarshal(raw.ToolInput, &input); err != nil {
				return nil, fmt.Errorf("decode DSH bash workdir: %w", err)
			}
			if input.Workdir != nil {
				working := *input.Workdir
				if !filepath.IsAbs(working) {
					working = filepath.Join(current, working)
				}
				resolved, err := pathidentity.ResolveExisting(working)
				raw.BashStateful = raw.BashStateful || err != nil || resolved != root
			}
		}
	}
	name := normalizePiOMPToolName(raw.ToolName)
	if raw.ToolName == "bash" && (raw.BashStateful || current != root) {
		// Preserve the named tool for explicit selectors without pretending its
		// command runs in a stateless repository-root Bash environment.
		name = "dsh:bash"
	}
	if raw.ToolName == "str_replace_editor" && (event == "dsh-pre-tool-use" || !bytes.Equal(bytes.TrimSpace(raw.ToolInput), []byte("{}"))) {
		var input struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(raw.ToolInput, &input); err != nil {
			return nil, fmt.Errorf("decode DSH str_replace_editor command: %w", err)
		}
		switch input.Command {
		case "view":
			name = "Read"
		case "create", "str_replace", "insert":
			name = "Write"
		}
	}
	if name == "apply_patch" {
		if raw.ToolInput, err = dshPatchInput(raw.ToolInput, root, current); err != nil {
			return nil, err
		}
	}
	if current != root && (name == "Read" || name == "Write" || name == "Edit") {
		raw.ToolInput, err = rebaseDSHFileInput(raw.ToolInput, root, current)
		if err != nil {
			return nil, err
		}
	}
	normalized := dshNormalizedPayload{
		SessionID:      strings.TrimSpace(raw.SessionID),
		ToolName:       name,
		ToolInput:      raw.ToolInput,
		ToolUseID:      strings.TrimSpace(raw.ToolCallID),
		Error:          strings.TrimSpace(raw.Error),
		ReconcRuntime:  "dsh",
		DSHEvent:       event,
		DSHCWD:         raw.CWD,
		DSHAgentID:     strings.TrimSpace(raw.AgentID),
		DSHRootCallID:  strings.TrimSpace(raw.RootCallID),
		DSHIsError:     raw.IsError,
		DSHObserved:    raw.Observed,
		StopHookActive: raw.StopHookActive,
	}
	if event == "dsh-pre-tool-use" {
		// The schema-backed built-in platform list is immutable under its
		// published identity; custom:dsh is the explicit selector namespace.
		normalized.MCP = newNativeMCPEnvelope(policy.MCPPlatform("custom:dsh"), raw.ToolName, raw.ToolInput, event, "", "")
	}
	body, err := json.Marshal(normalized)
	if err != nil {
		return nil, fmt.Errorf("normalize DSH payload: %w", err)
	}
	return body, nil
}

// rebaseDSHFileInput resolves relative file paths against the directory the
// tool runs in: repository-relative inside the repository, absolute outside
// it, so a path never appears to name a different repository file.
// dshPatchInput moves the patch text of the native `input` field to the one
// apply_patch uses, with paths relative to the repository.
func dshPatchInput(input json.RawMessage, root, cwd string) (json.RawMessage, error) {
	var fields map[string]interface{}
	if err := json.Unmarshal(input, &fields); err != nil {
		return nil, fmt.Errorf("decode DSH patch: %w", err)
	}
	patch, isPatch := patchCommandInput(fields)
	if !isPatch {
		return input, nil
	}
	if text, _ := patch["command"].(string); cwd != root {
		patch["command"] = rebasePatch(text, func(path string) string {
			if filepath.IsAbs(path) {
				return path
			}
			target := filepath.Join(cwd, path)
			relative, err := filepath.Rel(root, target)
			if err != nil || !filepath.IsLocal(relative) {
				return target
			}
			return filepath.ToSlash(relative)
		})
	}
	return json.Marshal(patch)
}

func rebaseDSHFileInput(input json.RawMessage, root, cwd string) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(input, &fields); err != nil {
		return nil, fmt.Errorf("decode DSH file input: %w", err)
	}
	for _, key := range []string{"file_path", "path"} {
		value, exists := fields[key]
		if !exists {
			continue
		}
		var path string
		if err := json.Unmarshal(value, &path); err != nil {
			return nil, fmt.Errorf("decode DSH %s: %w", key, err)
		}
		if path == "" || filepath.IsAbs(path) {
			continue
		}
		target := filepath.Join(cwd, path)
		relative, err := filepath.Rel(root, target)
		if err != nil {
			return nil, fmt.Errorf("resolve DSH %s: %w", key, err)
		}
		if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			relative = target
		}
		fields[key], err = json.Marshal(filepath.ToSlash(relative))
		if err != nil {
			return nil, fmt.Errorf("encode DSH %s: %w", key, err)
		}
	}
	return json.Marshal(fields)
}
