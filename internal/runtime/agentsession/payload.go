package agentsession

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/shellcommand"
)

// Hard limits per the threat model in docs/architecture.md.
const (
	// Hook payloads can contain complete file bodies for Read, Write, Edit, and
	// apply_patch events. Keep the cap finite for memory safety, but large
	// enough for real repository artifacts such as generated lockfiles and
	// multi-megabyte specifications.
	MaxPayloadBytes = 64 << 20 // 64 MiB
	MaxJSONDepth    = 32
	StdinTimeout    = 5 * time.Second
)

// WriteToolNames are Claude Code tool names that represent a file
// write. Mirrors the Python WRITE_TOOL_NAMES set.
var WriteToolNames = map[string]struct{}{
	"Edit":         {},
	"MultiEdit":    {},
	"Write":        {},
	"NotebookEdit": {},
	"TabWrite":     {},
	"StrReplace":   {},
	"Delete":       {},
	"apply_patch":  {},
	"edit":         {},
	"multiedit":    {},
	"write":        {},
	"notebookedit": {},
	"tabwrite":     {},
	"strreplace":   {},
	"delete":       {},
}

// ReadToolNames are tools that represent a file read.
var ReadToolNames = map[string]struct{}{"Read": {}, "read": {}, "TabRead": {}, "tabread": {}}

// CommandToolNames are tools that execute a shell command. Codex reports its
// unified shell tool as exec_command (functions.exec_command when namespaced);
// Claude Code reports its Windows shell tool as PowerShell.
var CommandToolNames = map[string]struct{}{"Bash": {}, "bash": {}, "PowerShell": {}, "powershell": {}, "exec_command": {}, "functions.exec_command": {}}

// ErrPayloadTooLarge is returned when stdin produces more than
// MaxPayloadBytes. Callers treat this as fail-closed for PreToolUse /
// Stop per the threat model.
var ErrPayloadTooLarge = errors.New("hook payload exceeds 64 MiB limit")

// ErrPayloadReadTimeout is returned when the host does not deliver the
// payload (EOF included) within StdinTimeout. Without this bound a host
// that spawns the hook but withholds stdin would wedge the process
// forever on platforms whose plugin layer has no own kill timer.
var ErrPayloadReadTimeout = errors.New("hook payload read timed out")

// ReadPayload reads up to MaxPayloadBytes from r, enforcing the size
// cap and the StdinTimeout deadline. The read runs in a goroutine
// because os.Stdin does not reliably support SetReadDeadline across
// platforms; on timeout the goroutine is abandoned (the process exits
// shortly after, so nothing leaks in practice).
func ReadPayload(r io.Reader) ([]byte, error) {
	return readPayloadWithTimeout(r, StdinTimeout)
}

func readPayloadWithTimeout(r io.Reader, timeout time.Duration) ([]byte, error) {
	type outcome struct {
		data []byte
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		limited := io.LimitReader(r, MaxPayloadBytes+1)
		data, err := io.ReadAll(limited)
		done <- outcome{data: data, err: err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case result := <-done:
		if result.err != nil {
			return nil, fmt.Errorf("read stdin: %w", result.err)
		}
		if int64(len(result.data)) > MaxPayloadBytes {
			return nil, ErrPayloadTooLarge
		}
		return result.data, nil
	case <-timer.C:
		return nil, ErrPayloadReadTimeout
	}
}

// ParsePayload decodes one hook payload with depth-limited JSON
// decoding. Returns a structured HookPayload with the fields the
// handlers care about; unknown keys are preserved in the Raw map for
// future-compat.
func ParsePayload(data []byte) (*HookPayload, error) {
	if len(data) == 0 {
		return nil, errors.New("hook payload is empty")
	}
	// Go's stdlib decoder doesn't expose a max-depth knob, so we
	// pre-scan the byte stream for brace/bracket depth before
	// delegating to Unmarshal. Cheap; runs in one pass.
	if err := checkJSONDepth(data, MaxJSONDepth); err != nil {
		return nil, err
	}

	var raw map[string]interface{}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&raw); err != nil {
		return nil, fmt.Errorf("hook payload is not valid JSON: %w", err)
	}
	var trailing interface{}
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("hook payload contains multiple JSON values")
		}
		return nil, fmt.Errorf("hook payload has trailing data: %w", err)
	}
	if raw == nil {
		return nil, errors.New("hook payload must be a JSON object")
	}
	return payloadFromMap(raw)
}

// HookPayload is the structured view of the JSON payload Claude Code /
// Codex sends on stdin. Fields we know about are typed; everything
// else stays in Raw for future forward-compat.
type HookPayload struct {
	SessionID          string
	Prompt             string
	ToolName           string
	ToolInput          map[string]interface{}
	ToolResponse       map[string]interface{}
	ToolUseID          string
	Error              string
	IsInterrupt        *bool
	StopHookActive     bool
	StrictContinuation bool
	MCP                *MCPPayload
	Raw                map[string]interface{}
}

// MCPPayload is the redacted platform-neutral MCP lifecycle envelope.
type MCPPayload struct {
	Platform          policy.MCPPlatform
	Tool              string
	ServerFingerprint string
	Phase             MCPEventPhase
	BlockingPreHook   bool
	InputValid        bool
	Outcome           string
}

// FilePath returns the first known file path field of tool_input without
// changing filename bytes, or "" if absent.
func (p *HookPayload) FilePath() string {
	paths := p.FilePaths()
	if len(paths) > 0 {
		return paths[0]
	}
	return ""
}

// FilePaths returns all known file paths addressed by the tool input.
// Codex reports apply_patch edits through tool_input.command, so parse
// the patch headers instead of treating the patch as a shell command.
func (p *HookPayload) FilePaths() []string {
	if p == nil || p.ToolInput == nil {
		return nil
	}
	var paths []string
	for _, key := range []string{"file_path", "filePath", "path", "file", "target", "absolute_path", "absolutePath", "relative_path", "relativePath", "target_file", "targetFile", "notebook_path", "notebookPath"} {
		if value, _ := p.ToolInput[key].(string); value != "" {
			paths = appendUniquePath(paths, value)
		}
	}
	if p.ToolName == "apply_patch" {
		paths = append(paths, parseApplyPatchPaths(p.Command())...)
	} else if values, several := p.ToolInput["paths"].([]interface{}); several && p.IsWriteTool() {
		// An edit of several files names them together.
		for _, value := range values {
			if path, _ := value.(string); path != "" {
				paths = append(paths, path)
			}
		}
	}
	return dedupePaths(paths)
}

// FilePathsIn returns FilePaths as the policy names them below root: a tool
// resolves a relative path in the directory the host reports for the call. A
// path outside root becomes absolute. Without a reported directory, relative
// paths belong to root.
func (p *HookPayload) FilePathsIn(root string) []string {
	paths := p.FilePaths()
	if len(paths) == 0 {
		return paths
	}
	directory, _ := p.Raw["cwd"].(string)
	if !filepath.IsAbs(directory) || filepath.Clean(directory) == root {
		return paths
	}
	for index, path := range paths {
		native := filepath.FromSlash(path)
		if filepath.VolumeName(native) != "" || os.IsPathSeparator(native[0]) {
			continue
		}
		target := filepath.Join(directory, native)
		if relative, err := filepath.Rel(root, target); err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			target = relative
		}
		paths[index] = filepath.ToSlash(target)
	}
	return dedupePaths(paths)
}

// Command returns the first known shell command field of tool_input,
// trimmed, or "" if absent. A PowerShell tool's command is returned in the
// Bash form that enumerates its invocations, so every policy check, recorded
// command, and command result analyzes the same normalized text.
func (p *HookPayload) Command() string {
	if p == nil || p.ToolInput == nil {
		return ""
	}
	for _, key := range []string{"command", "cmd", "script"} {
		if v, _ := p.ToolInput[key].(string); strings.TrimSpace(v) != "" {
			if strings.EqualFold(p.ToolName, "PowerShell") {
				return shellcommand.PowerShellAnalysisCommand(strings.TrimSpace(v))
			}
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ExitCode extracts the tool-response exit code, supporting all four
// historical spellings (exit_code, exitCode, status_code, statusCode).
// Returns nil if none are present.
func (p *HookPayload) ExitCode() *int {
	if p == nil || p.ToolResponse == nil {
		return nil
	}
	for _, key := range []string{"exit_code", "exitCode", "status_code", "statusCode"} {
		v, ok := p.ToolResponse[key]
		if !ok {
			continue
		}
		switch n := v.(type) {
		case json.Number:
			i64, err := n.Int64()
			if err != nil || int64(int(i64)) != i64 {
				continue
			}
			i := int(i64)
			return &i
		case float64:
			i := int(n)
			if float64(i) != n {
				continue
			}
			return &i
		case int:
			return &n
		}
	}
	return nil
}

// IsWriteTool reports whether the payload's tool_name is a write tool.
func (p *HookPayload) IsWriteTool() bool {
	_, ok := WriteToolNames[p.ToolName]
	return ok
}

// patchBegin starts the patch text that several hosts share.
const patchBegin = "*** Begin Patch"

// patchCommandInput puts the patch text of a tool input where apply_patch
// carries it. Hosts name the field differently or send the bare text.
func patchCommandInput(value interface{}) (map[string]interface{}, bool) {
	if text, isText := value.(string); isText {
		return map[string]interface{}{"command": text}, strings.Contains(text, patchBegin)
	}
	fields, isObject := value.(map[string]interface{})
	if !isObject {
		return nil, false
	}
	for _, key := range []string{"command", "input", "patch", "patchText", "patch_text"} {
		if text, _ := fields[key].(string); strings.Contains(text, patchBegin) {
			input := cloneObject(fields)
			input["command"] = text
			return input, true
		}
	}
	return nil, false
}

// rebasePatch rewrites every path of a patch.
func rebasePatch(patch string, rebase func(string) string) string {
	lines := strings.SplitAfter(patch, "\n")
	for index, line := range lines {
		for _, prefix := range patchPathPrefixes {
			if path, named := strings.CutPrefix(line, prefix); named {
				text := strings.TrimRight(path, "\r\n")
				lines[index] = prefix + rebase(text) + path[len(text):]
				break
			}
		}
	}
	return strings.Join(lines, "")
}

var patchPathPrefixes = []string{"*** Add File: ", "*** Update File: ", "*** Delete File: ", "*** Move to: "}

func parseApplyPatchPaths(patch string) []string {
	// Collect every referenced path without deduping here; the caller runs
	// one linear dedupePaths pass over the combined result, so this stays
	// O(n) instead of the O(n^2) a per-line appendUniquePath would cost on
	// large patches.
	var paths []string
	for _, line := range strings.Split(patch, "\n") {
		line = strings.TrimSuffix(line, "\r")
		for _, prefix := range patchPathPrefixes {
			if strings.HasPrefix(line, prefix) {
				if path := strings.TrimPrefix(line, prefix); path != "" {
					paths = append(paths, path)
				}
				break
			}
		}
	}
	return paths
}

func appendUniquePath(paths []string, path string) []string {
	if path == "" {
		return paths
	}
	for _, existing := range paths {
		if existing == path {
			return paths
		}
	}
	return append(paths, path)
}

func dedupePaths(paths []string) []string {
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		if path == "" {
			continue
		}
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}
		out = append(out, path)
	}
	return out
}

// IsReadTool reports whether the payload's tool_name is a read tool.
func (p *HookPayload) IsReadTool() bool {
	_, ok := ReadToolNames[p.ToolName]
	return ok
}

// IsCommandTool reports whether the payload's tool_name is a command
// tool.
func (p *HookPayload) IsCommandTool() bool {
	_, ok := CommandToolNames[p.ToolName]
	return ok
}

// payloadFromMap converts the raw decoded object into a HookPayload
// with the normalized session_id validated. Platform adapters must derive a
// stable identity before this boundary when the host omits one.
func payloadFromMap(raw map[string]interface{}) (*HookPayload, error) {
	sessionID, ok := raw["session_id"].(string)
	if !ok {
		return nil, errors.New("hook payload must include a non-empty 'session_id'")
	}
	if err := validateSessionID(sessionID); err != nil {
		return nil, fmt.Errorf("hook payload has invalid 'session_id': %w", err)
	}

	toolName, _ := raw["tool_name"].(string)
	toolName = copilotShellToolName(strings.TrimSpace(toolName), raw)

	prompt, _ := raw["prompt"].(string)
	prompt = strings.TrimSpace(prompt)

	toolInput, _ := raw["tool_input"].(map[string]interface{})
	if command, _ := toolInput["command"].(string); toolName == "background_process" && strings.TrimSpace(command) != "" {
		// Kilo Code starts this command in its shell without waiting for it.
		toolName, toolInput = "Bash", cloneObject(toolInput)
		toolInput["run_in_background"] = true
	}
	toolResponse, _ := raw["tool_response"].(map[string]interface{})
	toolUseID, _ := raw["tool_use_id"].(string)
	toolUseID = strings.TrimSpace(toolUseID)

	errString, _ := raw["error"].(string)
	errString = strings.TrimSpace(errString)

	var isInterrupt *bool
	if v, ok := raw["is_interrupt"].(bool); ok {
		isInterrupt = &v
	}

	stopHookActive, _ := raw["stop_hook_active"].(bool)
	strictContinuation, _ := raw["strict_continuation"].(bool)
	mcp, err := parseMCPPayload(raw["reconc_mcp"])
	if err != nil {
		return nil, err
	}

	return &HookPayload{
		SessionID:          sessionID,
		Prompt:             prompt,
		ToolName:           toolName,
		ToolInput:          toolInput,
		ToolResponse:       toolResponse,
		ToolUseID:          toolUseID,
		Error:              errString,
		IsInterrupt:        isInterrupt,
		StopHookActive:     stopHookActive,
		StrictContinuation: strictContinuation,
		MCP:                mcp,
		Raw:                raw,
	}, nil
}

func parseMCPPayload(raw interface{}) (*MCPPayload, error) {
	if raw == nil {
		return nil, nil
	}
	mapping, ok := raw.(map[string]interface{})
	if !ok {
		return nil, errors.New("hook payload reconc_mcp must be an object")
	}
	platformText, _ := mapping["platform"].(string)
	platform := policy.MCPPlatform(platformText)
	if !platform.Valid() {
		return nil, errors.New("hook payload reconc_mcp.platform is invalid")
	}
	tool, _ := mapping["tool"].(string)
	if tool == "" || strings.TrimSpace(tool) != tool {
		return nil, errors.New("hook payload reconc_mcp.tool must be an exact non-empty identity")
	}
	fingerprint, _ := mapping["server_fingerprint"].(string)
	if fingerprint != "" {
		probe := policy.MCPToolPolicy{
			Platform:          platform,
			ServerFingerprint: fingerprint,
			Tool:              tool,
			Effect:            policy.MCPEffectExternal,
		}
		if err := probe.Validate(); err != nil {
			return nil, fmt.Errorf("hook payload reconc_mcp.server_fingerprint is invalid: %w", err)
		}
	}
	blocking, _ := mapping["blocking_pre_hook"].(bool)
	inputValid, _ := mapping["input_valid"].(bool)
	phase := MCPEventPhase("")
	if rawPhase, present := mapping["phase"]; present {
		phaseText, ok := rawPhase.(string)
		if !ok {
			return nil, errors.New("hook payload reconc_mcp.phase must be before or after")
		}
		phase = MCPEventPhase(phaseText)
		if !phase.Valid() {
			return nil, errors.New("hook payload reconc_mcp.phase must be before or after")
		}
	}
	outcome, _ := mapping["outcome"].(string)
	if outcome != "" && outcome != "success" && outcome != "failure" {
		return nil, errors.New("hook payload reconc_mcp.outcome must be success or failure")
	}
	return &MCPPayload{
		Platform:          platform,
		Tool:              tool,
		ServerFingerprint: fingerprint,
		Phase:             phase,
		BlockingPreHook:   blocking,
		InputValid:        inputValid,
		Outcome:           outcome,
	}, nil
}

// checkJSONDepth scans for nesting depth without allocating a full
// parse tree. Depths > max produce an error. Fast-path: one linear
// scan over the bytes counting { / [ minus } / ] while respecting
// string boundaries and backslash escapes.
func checkJSONDepth(data []byte, max int) error {
	depth := 0
	inString := false
	escaped := false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{', '[':
			depth++
			if depth > max {
				return fmt.Errorf("hook payload exceeds %d levels of JSON nesting", max)
			}
		case '}', ']':
			if depth == 0 {
				return fmt.Errorf("unbalanced JSON closing bracket at byte %d", i)
			}
			depth--
		}
	}
	if depth != 0 {
		return errors.New("unbalanced JSON braces in hook payload")
	}
	return nil
}

// PayloadToolName returns the tool name a host payload carries under its
// snake_case or camelCase key, or "" when it carries none.
func PayloadToolName(payloadBytes []byte) string {
	var raw map[string]interface{}
	if json.Unmarshal(payloadBytes, &raw) != nil {
		return ""
	}
	return cursorFirstString(raw, "tool_name", "toolName")
}
