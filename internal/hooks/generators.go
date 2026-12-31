package hooks

import (
	"fmt"
	"strconv"
	"strings"
)

func generateGitPreCommit() *Artifact {
	content := `#!/bin/sh
# Managed by ` + "`" + `reconc hook install git-pre-commit` + "`" + `.
#
# Runs ` + "`" + `reconc ci --staged` + "`" + ` before every commit so that staged write paths
# are evaluated against the compiled policy lockfile. Exits non-zero on
# blocking violations, which aborts the commit.
#
# To bypass this hook for an individual commit, run ` + "`" + `git commit --no-verify` + "`" + `.
# To remove it, delete this file or run ` + "`" + `reconc hook install git-pre-commit
# --force` + "`" + ` to regenerate it.

set -eu
export RECONC_AUDIT=1

repo_root=$(git rev-parse --show-toplevel)

` + shellCandidateTrustFunction() + `
for dev_reconc in "$repo_root/tools/reconc/.build/bin/reconc" "$repo_root/.build/bin/reconc" "$repo_root/reconc"; do
    if reconc_candidate_trusted "$dev_reconc"; then
        exec "$dev_reconc" ci "$repo_root" --staged
    fi
done

` + shellBinaryResolver() + `
for reconc_dir in "$repo_root/tools/reconc/dist" "$repo_root/dist"; do
    resolve_status=0
    resolve_reconc_dir "$reconc_dir" || resolve_status=$?
    if [ "$resolve_status" -eq 0 ]; then
        exec "$resolved_reconc" ci "$repo_root" --staged
    fi
    if [ "$resolve_status" -eq 2 ]; then
        exit 2
    fi
done

` + shellPathLookup() + `
if find_path_reconc; then
    exec "$path_reconc" ci "$repo_root" --staged
fi

` + shellInstallCommand() + `echo "reconc pre-commit hook: no executable Reconc binary found. Install it: $reconc_install" >&2
exit 2
`
	return &Artifact{
		Kind:       KindGitPreCommit,
		TargetPath: GitPreCommitPath,
		Executable: true,
		Content:    content,
	}
}

func generateClaudeCode() (*Artifact, error) {
	timeouts, err := requiredTimeouts(KindClaudeCode,
		EventSessionStart, EventPostCompaction, EventUserPromptSubmit,
		EventPreToolUse, EventPermissionRequest, EventPermissionDenied,
		EventPostToolUse, EventPostToolUseFailure, EventSubagentStart,
		EventSubagentStop, EventPreCompaction, EventStop, EventStopFailure,
		EventSessionEnd, EventNotification, EventMCPBefore, EventMCPAfter,
		EventConfigChange,
	)
	if err != nil {
		return nil, err
	}
	blocksOnFailure, err := failClosedEvents(KindClaudeCode)
	if err != nil {
		return nil, err
	}
	// Route Claude Code events to reconc-specific runtime sub-actions. Exec
	// form needs a real executable on Windows, so `sh` runs the wrapper
	// script on every platform at the same process cost as a shebang exec.
	// Claude honors onFailure only from v2.1.295 and ignores it on Stop-like
	// events; on the gating routes a hook that cannot run blocks the action.
	command := func(event string, lifecycle Event) map[string]interface{} {
		entry := map[string]interface{}{
			"type":    "command",
			"command": "sh",
			"args": []interface{}{
				"${CLAUDE_PROJECT_DIR}/tools/reconc/bin/hook",
				event,
				"${CLAUDE_PROJECT_DIR}",
			},
			"timeout": timeouts[lifecycle],
		}
		if timeouts[lifecycle] == CheckedStopSeconds {
			entry["args"] = append(entry["args"].([]interface{}), strconv.Itoa(CheckedStopSeconds))
			entry["statusMessage"] = stopStatusMessage
		}
		if blocksOnFailure[lifecycle] && lifecycle != EventStop {
			entry["onFailure"] = "block"
		}
		return entry
	}
	// PowerShell is Claude Code's shell tool on Windows without Git Bash and
	// an opt-in elsewhere; it executes commands exactly like Bash.
	const guardedTools = "Edit|Write|MultiEdit|NotebookEdit|TabWrite|StrReplace|Delete|Bash|PowerShell"
	const evidenceTools = "Read|Edit|Write|MultiEdit|NotebookEdit|TabWrite|StrReplace|Delete|Bash|PowerShell"
	// Claude names every MCP call `mcp__<server>__<tool>`. The namespace needs
	// its own matcher group: a matcher built only from exact-match characters is
	// compared literally, so the regular expression cannot join the exact tool
	// alternations above without changing how they match.
	const mcpTools = "mcp__.*"
	template := map[string]interface{}{
		"hooks": map[string]interface{}{
			"SessionStart": []interface{}{
				map[string]interface{}{
					"matcher": "startup|resume|clear|fork",
					"hooks": []interface{}{
						command("claude-session-start", EventSessionStart),
					},
				},
				map[string]interface{}{
					"matcher": "compact",
					"hooks": []interface{}{
						command("claude-compaction-recovery", EventPostCompaction),
					},
				},
			},
			"UserPromptSubmit": []interface{}{
				map[string]interface{}{
					"hooks": []interface{}{command("claude-user-prompt-submit", EventUserPromptSubmit)},
				},
			},
			"PreToolUse": []interface{}{
				map[string]interface{}{
					"matcher": guardedTools,
					"hooks": []interface{}{
						command("claude-pre-tool-use", EventPreToolUse),
					},
				},
				map[string]interface{}{
					"matcher": mcpTools,
					"hooks": []interface{}{
						command("claude-mcp-before", EventMCPBefore),
					},
				},
			},
			"PreSkillShellCommand": []interface{}{
				map[string]interface{}{
					"matcher": "Bash|PowerShell",
					"hooks": []interface{}{
						command("claude-pre-skill-shell-command", EventPreToolUse),
					},
				},
			},
			"PermissionRequest": []interface{}{
				map[string]interface{}{
					"matcher": guardedTools,
					"hooks": []interface{}{
						command("claude-permission-request", EventPermissionRequest),
					},
				},
			},
			"PermissionDenied": []interface{}{
				map[string]interface{}{
					"matcher": guardedTools,
					"hooks":   []interface{}{command("claude-permission-denied", EventPermissionDenied)},
				},
			},
			"PostToolUse": []interface{}{
				map[string]interface{}{
					"matcher": evidenceTools,
					"hooks": []interface{}{
						command("claude-post-tool-use", EventPostToolUse),
					},
				},
				map[string]interface{}{
					"matcher": mcpTools,
					"hooks": []interface{}{
						command("claude-mcp-after", EventMCPAfter),
					},
				},
			},
			"PostToolUseFailure": []interface{}{
				map[string]interface{}{
					"matcher": evidenceTools,
					"hooks": []interface{}{
						command("claude-post-tool-use-failure", EventPostToolUseFailure),
					},
				},
				map[string]interface{}{
					"matcher": mcpTools,
					"hooks": []interface{}{
						command("claude-mcp-after", EventMCPAfter),
					},
				},
			},
			"Notification":  []interface{}{map[string]interface{}{"hooks": []interface{}{command("claude-notification", EventNotification)}}},
			"SubagentStart": []interface{}{map[string]interface{}{"hooks": []interface{}{command("claude-subagent-start", EventSubagentStart)}}},
			"SubagentStop":  []interface{}{map[string]interface{}{"hooks": []interface{}{command("claude-subagent-stop", EventSubagentStop)}}},
			"PreCompact":    []interface{}{map[string]interface{}{"hooks": []interface{}{command("claude-pre-compaction", EventPreCompaction)}}},
			"PostCompact":   []interface{}{map[string]interface{}{"hooks": []interface{}{command("claude-post-compaction", EventPostCompaction)}}},
			"Stop": []interface{}{
				map[string]interface{}{
					"hooks": []interface{}{
						command("claude-stop", EventStop),
					},
				},
			},
			"StopFailure": []interface{}{map[string]interface{}{"hooks": []interface{}{command("claude-stop-failure", EventStopFailure)}}},
			"SessionEnd": []interface{}{
				map[string]interface{}{
					"hooks": []interface{}{
						command("claude-session-end", EventSessionEnd),
					},
				},
			},
			// Settings files are hot-reloaded; the gate keeps a change that
			// disables Reconc's hooks out of the running session. Managed
			// policy cannot be blocked and skills cannot disable hooks.
			"ConfigChange": []interface{}{
				map[string]interface{}{
					"matcher": "user_settings|project_settings|local_settings",
					"hooks": []interface{}{
						command("claude-config-change", EventConfigChange),
					},
				},
			},
		},
	}
	return jsonHookArtifact(&Artifact{
		Kind:       KindClaudeCode,
		TargetPath: ClaudeCodeSettingsPath,
		Executable: false,
	}, template)
}

// Codex uses Rust regex without look-around. Match every nonempty local name
// by the first character that differs from the reserved mcp__ prefix, including
// shorter prefix names. This partitions generic and MCP routes without running
// two hook processes for one tool call or maintaining a stale tool allowlist.
const codexLocalToolMatcher = `^(?:[^m]|m(?:[^c]|$)|mc(?:[^p]|$)|mcp(?:[^_]|$)|mcp_(?:[^_]|$))`

func generateCodex() (*Artifact, error) {
	timeouts, err := requiredTimeouts(KindCodex,
		EventSessionStart, EventUserPromptSubmit, EventPreToolUse,
		EventPermissionRequest, EventPostToolUse, EventPreCompaction,
		EventPostCompaction, EventSubagentStart, EventSubagentStop, EventStop,
		EventSessionEnd, EventInterrupt, EventMCPBefore, EventMCPAfter,
	)
	if err != nil {
		return nil, err
	}
	blocksOnFailure, err := failClosedEvents(KindCodex)
	if err != nil {
		return nil, err
	}
	command := func(event string, lifecycle Event, statusMessage string) map[string]interface{} {
		entry := map[string]interface{}{
			"type":    "command",
			"command": shellRuntimeCommand(".", event),
			"timeout": timeouts[lifecycle],
		}
		if timeouts[lifecycle] == CheckedStopSeconds {
			entry["command"] = shellRuntimeCommand(".", event, strconv.Itoa(CheckedStopSeconds))
			statusMessage = stopStatusMessage
		}
		if statusMessage != "" {
			entry["statusMessage"] = statusMessage
		}
		// Without it a timeout or a crash lets the call run. A failing Stop
		// stays with the host, so a broken hook cannot hold a session open.
		if blocksOnFailure[lifecycle] && !isStopEvent(lifecycle) {
			entry["onFailure"] = "block"
		}
		return entry
	}
	template := map[string]interface{}{
		"hooks": map[string]interface{}{
			"SessionStart": []interface{}{
				map[string]interface{}{
					"matcher": "startup|resume|clear|fork",
					"hooks": []interface{}{
						command("codex-session-start", EventSessionStart, "reconc: initializing policy session"),
					},
				},
				map[string]interface{}{
					"matcher": "compact",
					"hooks": []interface{}{
						command("codex-compaction-recovery", EventPostCompaction, ""),
					},
				},
			},
			"UserPromptSubmit": []interface{}{
				map[string]interface{}{
					"hooks": []interface{}{command("codex-user-prompt-submit", EventUserPromptSubmit, "")},
				},
			},
			"PreToolUse": []interface{}{
				map[string]interface{}{
					"matcher": codexLocalToolMatcher,
					"hooks": []interface{}{
						command("codex-pre-tool-use", EventPreToolUse, ""),
					},
				},
				// Keep the reserved MCP prefix disjoint from local tool names.
				map[string]interface{}{
					"matcher": "^mcp__",
					"hooks": []interface{}{
						command("codex-mcp-before", EventMCPBefore, ""),
					},
				},
			},
			"PermissionRequest": []interface{}{
				map[string]interface{}{
					"matcher": "*",
					"hooks": []interface{}{
						command("codex-permission-request", EventPermissionRequest, ""),
					},
				},
			},
			"PostToolUse": []interface{}{
				map[string]interface{}{
					"matcher": codexLocalToolMatcher,
					"hooks": []interface{}{
						command("codex-post-tool-use", EventPostToolUse, ""),
					},
				},
				map[string]interface{}{
					"matcher": "^mcp__",
					"hooks": []interface{}{
						command("codex-mcp-after", EventMCPAfter, ""),
					},
				},
			},
			"PreCompact":    []interface{}{map[string]interface{}{"hooks": []interface{}{command("codex-pre-compaction", EventPreCompaction, "")}}},
			"PostCompact":   []interface{}{map[string]interface{}{"hooks": []interface{}{command("codex-post-compaction", EventPostCompaction, "")}}},
			"Interrupt":     []interface{}{map[string]interface{}{"hooks": []interface{}{command("codex-interrupt", EventInterrupt, "")}}},
			"SubagentStart": []interface{}{map[string]interface{}{"hooks": []interface{}{command("codex-subagent-start", EventSubagentStart, "")}}},
			"SubagentStop":  []interface{}{map[string]interface{}{"hooks": []interface{}{command("codex-subagent-stop", EventSubagentStop, "")}}},
			"Stop": []interface{}{
				map[string]interface{}{
					"hooks": []interface{}{
						command("codex-stop", EventStop, ""),
					},
				},
			},
			"SessionEnd": []interface{}{
				map[string]interface{}{
					"hooks": []interface{}{
						command("codex-session-end", EventSessionEnd, ""),
					},
				},
			},
		},
	}
	return jsonHookArtifact(&Artifact{
		Kind:       KindCodex,
		TargetPath: CodexHooksPath,
		Executable: false,
	}, template)
}

func generateCursor() (*Artifact, error) {
	platform, ok := PlatformForKind(KindCursor)
	if !ok {
		return nil, hookGeneratorError("missing hook platform: %s", KindCursor)
	}
	if err := validatePlatform(platform); err != nil {
		return nil, err
	}
	hookEntries := map[string]interface{}{}
	for _, capability := range platform.Capabilities {
		if capability.Support == SupportUnsupported {
			continue
		}
		for _, binding := range capability.Bindings {
			if binding.Compatibility || binding.RuntimeEvent == "" {
				continue
			}
			entry := map[string]interface{}{
				"command": runtimeCommand(".", binding.RuntimeEvent),
				"timeout": capability.TimeoutSeconds,
			}
			if binding.ResponseMode == CursorResponseDecision || binding.ResponseMode == CursorResponseStopFollowup {
				entry["failClosed"] = capability.ErrorPolicy == FailureBlock && capability.TimeoutPolicy == FailureBlock
			} else {
				entry["failClosed"] = false
			}
			if binding.Matcher != "" {
				entry["matcher"] = binding.Matcher
			}
			if binding.LoopLimit > 0 {
				entry["loop_limit"] = binding.LoopLimit
			}
			entries, _ := hookEntries[binding.NativeEvent].([]interface{})
			hookEntries[binding.NativeEvent] = append(entries, entry)
		}
	}
	template := map[string]interface{}{
		"version": 1,
		"hooks":   hookEntries,
	}
	return jsonHookArtifact(&Artifact{
		Kind:       KindCursor,
		TargetPath: CursorHooksPath,
		Executable: false,
	}, template)
}

func generateAntigravity() (*Artifact, error) {
	timeouts, err := requiredTimeouts(KindAntigravity,
		EventSessionStart, EventPreToolUse, EventPostToolUse, EventSessionEnd, EventStop,
	)
	if err != nil {
		return nil, err
	}
	repoExpr := "."
	command := func(event string, lifecycle Event) map[string]interface{} {
		return map[string]interface{}{
			"type":    "command",
			"command": runtimeCommand(repoExpr, event),
			"timeout": timeouts[lifecycle],
		}
	}
	preToolMatcher := strings.Join([]string{
		"write_file",
		"edit_file",
		"write_to_file",
		"replace_file_content",
		"multi_replace_file_content",
		"run_command",
		"manage_task",
	}, "|")
	postToolMatcher := strings.Join([]string{
		"read_file",
		"write_file",
		"edit_file",
		"view_file",
		"write_to_file",
		"replace_file_content",
		"multi_replace_file_content",
		"list_dir",
		"find_by_name",
		"grep_search",
		"run_command",
	}, "|")
	toolEntry := func(event string, lifecycle Event, matcher string) map[string]interface{} {
		return map[string]interface{}{
			"matcher": matcher,
			"hooks": []interface{}{
				command(event, lifecycle),
			},
		}
	}
	template := map[string]interface{}{
		"reconc": map[string]interface{}{
			"PreInvocation": []interface{}{
				command("antigravity-pre-invocation", EventSessionStart),
			},
			"PreToolUse": []interface{}{
				toolEntry("antigravity-pre-tool-use", EventPreToolUse, preToolMatcher),
			},
			"PostToolUse": []interface{}{
				toolEntry("antigravity-post-tool-use", EventPostToolUse, postToolMatcher),
			},
			"PostInvocation": []interface{}{
				command("antigravity-post-invocation", EventSessionEnd),
			},
			"Stop": []interface{}{
				command("antigravity-stop", EventStop),
			},
		},
	}
	return jsonHookArtifact(&Artifact{
		Kind:       KindAntigravity,
		TargetPath: AntigravityHooksPath,
		Executable: false,
	}, template)
}

func jsonHookArtifact(artifact *Artifact, value any) (*Artifact, error) {
	data, err := marshalHostJSON(value)
	if err != nil {
		return nil, hookGeneratorError("marshal %s hook artifact: %v", artifact.Kind, err)
	}
	artifact.Content = string(data) + "\n"
	return artifact, nil
}

func generateKimiCode() (*Artifact, error) {
	platform, ok := PlatformForKind(KindKimiCode)
	if !ok {
		return nil, hookGeneratorError("missing hook platform: %s", KindKimiCode)
	}
	if err := validatePlatform(platform); err != nil {
		return nil, err
	}
	var body strings.Builder
	// The leading newline belongs to the managed block. Appending and later
	// removing the block therefore preserves the user's original EOF newline
	// byte-for-byte, whether it was present or absent.
	body.WriteByte('\n')
	body.WriteString(KimiCodeManagedBlockStart)
	body.WriteByte('\n')
	for _, capability := range platform.Capabilities {
		if capability.Support == SupportUnsupported {
			continue
		}
		for _, binding := range capability.Bindings {
			if binding.Compatibility || binding.RuntimeEvent == "" {
				continue
			}
			body.WriteString("[[hooks]]\n")
			fmt.Fprintf(&body, "event = %q\n", binding.NativeEvent)
			fmt.Fprintf(&body, "command = %q\n", "reconc hook kimi-runtime "+KimiCodeRuntimeContract+" "+binding.RuntimeEvent)
			fmt.Fprintf(&body, "timeout = %d\n\n", capability.TimeoutSeconds)
		}
	}
	body.WriteString(KimiCodeManagedBlockEnd)
	body.WriteByte('\n')
	return &Artifact{
		Kind:       KindKimiCode,
		TargetPath: KimiCodeConfigDisplayPath,
		Content:    body.String(),
	}, nil
}

func runtimeCommand(repoExpr, event string) string {
	return fmt.Sprintf(`sh -c '%s'`, shellRuntimeCommand(repoExpr, event))
}

func shellRuntimeCommand(repoExpr, event string, more ...string) string {
	rest := strings.Join(append([]string{`"$repo"`}, more...), " ")
	return fmt.Sprintf(`repo="%s"; hook="$repo/tools/reconc/bin/hook"; if [ -x "$hook" ]; then exec "$hook" %s %s; fi; repo="$(git -C "$repo" rev-parse --show-toplevel 2>/dev/null || printf "%%s" "$repo")"; RECONC_HOOK_REPO_RESOLVED=1 exec "$repo/tools/reconc/bin/hook" %s %s`, repoExpr, event, rest, event, rest)
}

// stopStatusMessage is what a person reads while the end of a turn is checked.
const stopStatusMessage = "reconc: checking the work"
