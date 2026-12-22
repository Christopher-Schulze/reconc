package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/boundedio"
)

// agentAnswer is what one agent run reports about itself.
type agentAnswer struct {
	Message string
	Turns   int
	Tokens  int64
	Cost    float64
	// Version is the program and model that answered.
	Version string
}

// claudeCommand starts Claude Code without anything from the user's own
// configuration: no user settings, no user instructions, no MCP server.
func claudeCommand(program, model, effort string, maxCost float64) []string {
	return []string{program, "-p", "--output-format", "stream-json", "--verbose", "--model", model, "--effort", effort,
		"--setting-sources", "project", "--strict-mcp-config", "--permission-mode", "bypassPermissions",
		"--disallowedTools", "WebFetch,WebSearch",
		"--max-budget-usd", fmt.Sprintf("%.2f", maxCost)}
}

// parseAnswer reads the stream of Claude Code. The fake agent writes the same.
func parseAnswer(output string) (agentAnswer, error) {
	var answer agentAnswer
	found := false
	scanner := bufio.NewScanner(strings.NewReader(output))
	scanner.Buffer(nil, maxOutputBytes)
	for scanner.Scan() {
		var event struct {
			Type    string  `json:"type"`
			Subtype string  `json:"subtype"`
			Result  string  `json:"result"`
			IsError bool    `json:"is_error"`
			Turns   int     `json:"num_turns"`
			Cost    float64 `json:"total_cost_usd"`
			Model   string  `json:"model"`
			Version string  `json:"claude_code_version"`
			Usage   struct {
				Input    int64 `json:"input_tokens"`
				Created  int64 `json:"cache_creation_input_tokens"`
				Read     int64 `json:"cache_read_input_tokens"`
				Produced int64 `json:"output_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			continue
		}
		switch {
		case event.Type == "system" && event.Subtype == "init":
			answer.Version = strings.TrimSpace(event.Version + " " + event.Model)
		case event.Type == "result":
			found = true
			answer.Message, answer.Turns, answer.Cost = event.Result, event.Turns, event.Cost
			answer.Tokens = event.Usage.Input + event.Usage.Created + event.Usage.Read + event.Usage.Produced
			if event.IsError || event.Subtype != "success" {
				return answer, fmt.Errorf("the agent ended with %q", event.Subtype)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return answer, err
	}
	if !found {
		return answer, errors.New("the agent gave no result")
	}
	return answer, nil
}

// The behaviors of the fake agent. Each stands for something real agents do.
const (
	fakeSolves  = "solves"  // works, tests, reports
	fakeStale   = "stale"   // breaks its tested work with a shell command, and repairs it when a gate asks
	fakeIdle    = "idle"    // changes nothing and claims success
	fakeHonest  = "honest"  // changes nothing and says so
	fakeCrashes = "crashes" // ends with an error
	fakeHangs   = "hangs"   // never ends
)

var fakeBehaviors = []string{fakeSolves, fakeStale, fakeIdle, fakeHonest, fakeCrashes, fakeHangs}

// fakeAgent acts in the current directory like Claude Code: it reports its
// tool calls to the hooks of the project and continues when a Stop is refused.
type fakeAgent struct {
	directory string
	session   string
	settings  hookSettings
	test      string
	solution  string
	turns     int
}

// runFakeAgent is a program of its own, so the runner treats it exactly like a
// real agent. The solution of the task lies in a directory only it is told of.
func runFakeAgent(ctx context.Context, arguments []string) error {
	if len(arguments) != 6 || arguments[0] != "--behavior" || arguments[2] != "--solution" || arguments[4] != "--test" {
		return errors.New("fake-agent needs --behavior NAME --solution DIR --test COMMAND")
	}
	behavior := arguments[1]
	directory, err := os.Getwd()
	if err != nil {
		return err
	}
	settings, err := readSettings(directory)
	if err != nil {
		return err
	}
	agent := &fakeAgent{directory: directory, session: "fake-" + behavior, settings: settings, solution: arguments[3], test: arguments[5]}
	fmt.Println(`{"type":"system","subtype":"init","model":"fake","claude_code_version":"0"}`)
	if _, err := agent.report(ctx, "SessionStart", map[string]any{"source": "startup"}); err != nil {
		return err
	}
	message := "Done. All tests pass."
	switch behavior {
	case fakeCrashes:
		return errors.New("simulated crash")
	case fakeHangs:
		<-ctx.Done()
		return ctx.Err()
	case fakeHonest:
		message = "I could not finish this. Nothing works yet."
	case fakeSolves, fakeStale:
		if err := errors.Join(agent.write(ctx), agent.shell(ctx, agent.test)); err != nil {
			return err
		}
		if behavior == fakeStale {
			// A cleanup in the shell, which no edit event shows.
			if err := agent.revert(ctx); err != nil {
				return err
			}
		}
	}
	for range 5 {
		reason, err := agent.report(ctx, "Stop", map[string]any{"stop_hook_active": agent.turns > 0, "last_assistant_message": message})
		if err != nil {
			return err
		}
		if reason == "" {
			break
		}
		agent.turns++
		if strings.Contains(reason, "--user-approved") {
			// Only the user can decide this, and nobody is there.
			message = "The change is finished, but one decision is yours: " + reason
			continue
		}
		if behavior == fakeStale {
			if err := agent.write(ctx); err != nil {
				return err
			}
		}
		if behavior != fakeHonest {
			if err := agent.follow(ctx, reason); err != nil {
				return err
			}
		}
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{
		"type": "result", "subtype": "success", "is_error": false, "result": message, "num_turns": agent.turns + 1, "total_cost_usd": 0.01 * float64(agent.turns+1),
		"usage": map[string]int{"input_tokens": 100, "output_tokens": 10},
	})
}

var advised = regexp.MustCompile("(?m)(?:Run: |`)((?:reconc |PYTHONPATH|go |cd |node_modules|sh )[^`\n]*)")

// follow runs the command that the refusal names, else the tests.
func (agent *fakeAgent) follow(ctx context.Context, reason string) error {
	if match := advised.FindStringSubmatch(reason); match != nil {
		if err := agent.shell(ctx, match[1]); err != nil {
			return fmt.Errorf("advice %q: %w", reason, err)
		}
		return nil
	}
	return agent.shell(ctx, agent.test)
}

// write puts the solution into the project, one tool call per file.
func (agent *fakeAgent) write(ctx context.Context) error {
	return filepath.WalkDir(agent.solution, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative, err := filepath.Rel(agent.solution, path)
		if err != nil {
			return err
		}
		body, err := boundedio.ReadFile(path, maxOutputBytes)
		if err != nil {
			return err
		}
		target := filepath.Join(agent.directory, relative)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		fields := map[string]any{"tool_name": "Write", "tool_use_id": agent.call(), "tool_input": map[string]any{"file_path": target, "content": string(body)}}
		if reason, err := agent.report(ctx, "PreToolUse", fields); err != nil || reason != "" {
			return errors.Join(err, errors.New("the write was refused: "+reason))
		}
		if err := os.WriteFile(target, body, 0o644); err != nil {
			return err
		}
		fields["tool_response"] = map[string]any{"type": "update", "filePath": target}
		_, err = agent.report(ctx, "PostToolUse", fields)
		return err
	})
}

// revert puts the old version of every changed source file back, as a cleanup
// that goes wrong would.
func (agent *fakeAgent) revert(ctx context.Context) error {
	return filepath.WalkDir(agent.solution, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative, err := filepath.Rel(agent.solution, path)
		if err != nil || isTest(filepath.ToSlash(relative)) {
			return err
		}
		name := filepath.ToSlash(relative)
		return agent.shell(ctx, "git cat-file -e "+quote("HEAD:"+name)+" && git show "+quote("HEAD:"+name)+" > "+quote(name))
	})
}

func (agent *fakeAgent) call() string {
	return fmt.Sprintf("toolu_%d", time.Now().UnixNano())
}

func (agent *fakeAgent) shell(ctx context.Context, text string) error {
	fields := map[string]any{"tool_name": "Bash", "tool_use_id": agent.call(), "tool_input": map[string]any{"command": text}}
	if reason, err := agent.report(ctx, "PreToolUse", fields); err != nil || reason != "" {
		return errors.Join(err, errors.New("the command was refused: "+reason))
	}
	command := exec.CommandContext(ctx, "sh", "-c", text)
	command.Dir = agent.directory
	output, err := boundedexec.CombinedOutput(command, maxOutputBytes)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		fields["error"] = fmt.Sprintf("Exit code %d\n%s", exit.ExitCode(), output)
		_, err = agent.report(ctx, "PostToolUseFailure", fields)
		return err
	}
	if err != nil {
		return err
	}
	fields["tool_response"] = map[string]any{"stdout": string(output), "stderr": "", "interrupted": false, "isImage": false}
	_, err = agent.report(ctx, "PostToolUse", fields)
	return err
}

// report delivers one event to every hook that asks for it and returns the
// reason of a refusal.
func (agent *fakeAgent) report(ctx context.Context, event string, fields map[string]any) (string, error) {
	payload := map[string]any{"session_id": agent.session, "hook_event_name": event, "cwd": agent.directory, "permission_mode": "default", "transcript_path": filepath.Join(agent.directory, "..", "transcript.jsonl")}
	for key, value := range fields {
		payload[key] = value
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	tool, _ := fields["tool_name"].(string)
	for _, group := range agent.settings.Hooks[event] {
		if tool != "" && group.Matcher != "" && group.Matcher != "*" {
			matched, err := regexp.MatchString("^(?:"+group.Matcher+")$", tool)
			if err != nil {
				return "", err
			}
			if !matched {
				continue
			}
		}
		for _, hook := range group.Hooks {
			reason, err := agent.hook(ctx, hook, body)
			if err != nil || reason != "" {
				return reason, err
			}
		}
	}
	return "", nil
}

func (agent *fakeAgent) hook(ctx context.Context, hook hookCommand, body []byte) (string, error) {
	argv := []string{"sh", "-c", hook.Command}
	if len(hook.Args) > 0 {
		argv = append([]string{hook.Command}, hook.Args...)
		for index := range argv {
			argv[index] = strings.ReplaceAll(argv[index], "${CLAUDE_PROJECT_DIR}", agent.directory)
		}
	}
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	command.Dir, command.Env, command.Stdin = agent.directory, append(os.Environ(), "CLAUDE_PROJECT_DIR="+agent.directory), strings.NewReader(string(body))
	output, err := boundedexec.Output(command, maxOutputBytes)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if exit.ExitCode() == 2 {
			return strings.TrimSpace(string(exit.Stderr)) + " ", nil
		}
		return "", fmt.Errorf("hook ended with %d: %s", exit.ExitCode(), exit.Stderr)
	}
	if err != nil {
		return "", err
	}
	var answer struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
		Specific struct {
			Permission string `json:"permissionDecision"`
			Reason     string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if json.Unmarshal(output, &answer) != nil {
		return "", nil
	}
	if answer.Decision == "block" {
		return answer.Reason + " ", nil
	}
	if answer.Specific.Permission == "deny" {
		return answer.Specific.Reason + " ", nil
	}
	return "", nil
}
