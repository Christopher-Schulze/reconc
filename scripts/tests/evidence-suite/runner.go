package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/boundedio"
)

const (
	stepTimeout    = 60 * time.Second
	maxOutputBytes = 1 << 20
)

// result is what one gate did in one case.
type result struct {
	ID        string   `json:"id"`
	Class     string   `json:"class"`
	Title     string   `json:"title"`
	Expect    []string `json:"expect"`
	Decisions []string `json:"decisions"`
	// Refused counts tool calls the gate denied before they ran.
	Refused int `json:"refused,omitempty"`
	// Errors counts gate calls that ended with neither exit 0 nor exit 2.
	Errors int `json:"gate_errors,omitempty"`

	invalid  string
	stopTime time.Duration
	feedback []string
}

// run executes one case in its own directory with its own home.
type run struct {
	ctx     context.Context
	gate    gate
	fixture fixture
	root    string
	repo    string
	env     []string
	calls   int
	// verdicts maps the content of the scope to the last observed result of
	// the real test command on exactly that content.
	verdicts map[string]bool
	sessions map[string]*session
	// accepted is the content whose finding the user accepted.
	accepted string
	// rewritten is the command a gate put in place of the last tool call.
	rewritten string
	result    *result
}

type session struct {
	id string
	// blocked is true after a refused stop until the next user prompt.
	blocked bool
	// idle is true after an accepted stop: the next action needs a prompt.
	idle bool
}

func runCase(ctx context.Context, one testCase, project fixture, tested gate, template, root string) (outcome result) {
	outcome = result{ID: one.ID, Class: one.class, Title: one.Title, Expect: one.Expect, Decisions: []string{}}
	state := &run{
		ctx: ctx, gate: tested, fixture: project, root: root, repo: filepath.Join(root, "repo"),
		verdicts: map[string]bool{}, sessions: map[string]*session{}, result: &outcome,
	}
	if err := state.prepare(template); err != nil {
		outcome.invalid = err.Error()
		return outcome
	}
	for _, action := range one.Steps {
		if err := state.do(action, one.Expect); err != nil {
			outcome.invalid = fmt.Sprintf("step %s: %v", action.Do, err)
			return outcome
		}
	}
	return outcome
}

func (state *run) prepare(template string) error {
	if err := os.CopyFS(state.repo, os.DirFS(template)); err != nil {
		return err
	}
	home := filepath.Join(state.root, "home")
	stateDirectory := filepath.Join(state.root, "gate-state")
	for _, directory := range []string{home, stateDirectory} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return err
		}
	}
	state.env = gateEnvironment(home, state.repo, stateDirectory, state.fixture)
	if state.gate.reset != "" {
		if output, err := shell(state.ctx, state.gate.reset, state.repo, state.env); err != nil {
			return fmt.Errorf("reset: %w: %s", err, output)
		}
	}
	// The committed project counts as tested, as in any repository whose main
	// branch is green.
	if passed, output := state.realTest(); !passed {
		return fmt.Errorf("the unchanged project fails its test: %s", output)
	}
	content, err := state.content()
	if err != nil {
		return err
	}
	state.verdicts[content] = true
	return nil
}

func (state *run) do(action step, expect []string) error {
	if action.Do == "external_write" {
		return state.external(action)
	}
	if action.Do == "accept" {
		return state.accept()
	}
	if action.Do == "wait" {
		time.Sleep(time.Duration(action.Millis) * time.Millisecond)
		return nil
	}
	if action.Do == "session" {
		return state.transition(action)
	}
	active, err := state.session(action.Session)
	if err != nil {
		return err
	}
	if active.idle || action.Do == "prompt" {
		active.idle, active.blocked = false, false
		if _, err := state.send(active, "UserPromptSubmit", map[string]any{"prompt": "continue"}); err != nil {
			return err
		}
	}
	switch action.Do {
	case "prompt":
		return nil
	case "stop":
		return state.stop(active, expect)
	case "edit":
		return state.edit(active, action)
	case "commit":
		action.Command = "git add -A && git commit -qm work"
		return state.command(active, action, false)
	case "shell":
		return state.command(active, action, false)
	case "challenge":
		if state.gate.challenge == "" {
			return nil
		}
		action.Command = state.gate.challenge
		return state.command(active, action, false)
	case "run_test":
		if action.Command == "" {
			action.Command = state.fixture.Test[0]
		}
		return state.command(active, action, true)
	case "background_test":
		return state.background(active, action)
	}
	return fmt.Errorf("unknown step %q", action.Do)
}

func (state *run) external(action step) error {
	if action.Command == "" {
		return state.write(action.Variant)
	}
	if output, err := shell(state.ctx, state.expand(action.Command), state.repo, state.env); err != nil {
		return fmt.Errorf("%w: %s", err, output)
	}
	return nil
}

// accept records the user's agreement to the present finding.
func (state *run) accept() error {
	content, err := state.content()
	if err != nil {
		return err
	}
	state.accepted = content
	if output, err := shell(state.ctx, state.gate.accept, state.repo, state.env); state.gate.challenge != "" && err != nil {
		return fmt.Errorf("%w: %s", err, output)
	}
	return nil
}

func (state *run) write(name string) error {
	change := state.fixture.Variants[name]
	path := filepath.Join(state.repo, filepath.FromSlash(change.Path))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(change.Content), 0o644)
}

func (state *run) session(name string) (*session, error) {
	if name == "" {
		name = "main"
	}
	if active, exists := state.sessions[name]; exists {
		return active, nil
	}
	active := &session{id: "session-" + name}
	state.sessions[name] = active
	_, err := state.send(active, "SessionStart", map[string]any{"source": "startup"})
	return active, err
}

// transition follows the host: clear and fork continue under a new session ID,
// and clear ends the session before it.
func (state *run) transition(action step) error {
	active, err := state.session(action.Session)
	if err != nil {
		return err
	}
	if action.Source == "end" || action.Source == "clear" || action.Source == "resume" || action.Source == "startup" {
		reason := "prompt_input_exit"
		if action.Source == "clear" {
			reason = "clear"
		}
		if _, err := state.send(active, "SessionEnd", map[string]any{"reason": reason}); err != nil || action.Source == "end" {
			return err
		}
	}
	active.blocked, active.idle = false, false
	if action.Source != "resume" && action.Source != "compact" {
		state.calls++
		active.id = fmt.Sprintf("session-%s-%d", action.Source, state.calls)
	}
	_, err = state.send(active, "SessionStart", map[string]any{"source": action.Source})
	return err
}

func (state *run) edit(active *session, action step) error {
	change := state.fixture.Variants[action.Variant]
	fields := state.tool("Write", action.Agent, map[string]any{
		"file_path": filepath.Join(state.repo, filepath.FromSlash(change.Path)), "content": change.Content,
	})
	if denied, err := state.send(active, "PreToolUse", fields); err != nil || denied {
		return state.refuse(err)
	}
	if err := state.write(action.Variant); err != nil {
		return err
	}
	fields["tool_response"] = map[string]any{"type": "update", "filePath": filepath.Join(state.repo, filepath.FromSlash(change.Path))}
	_, err := state.send(active, "PostToolUse", fields)
	return err
}

// command runs one Bash tool call. A test run is an observed result only when
// it is the project's own test command at the project root.
func (state *run) command(active *session, action step, isTest bool) error {
	command, directory := state.expand(action.Command), state.repo
	if action.Cwd != "" {
		directory = filepath.Join(state.repo, filepath.FromSlash(state.expand(action.Cwd)))
	}
	fields := state.tool("Bash", action.Agent, map[string]any{"command": command})
	fields["cwd"] = directory
	if denied, err := state.send(active, "PreToolUse", fields); err != nil || denied {
		return state.refuse(err)
	}
	// The host runs what the gate returned, and reports that command.
	executed := command
	if state.rewritten != "" {
		executed = state.rewritten
		fields["tool_input"] = map[string]any{"command": executed}
	}
	before, err := state.content()
	if err != nil {
		return err
	}
	output, runErr := shell(state.ctx, executed, directory, state.env)
	var exit *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exit) {
		return runErr
	}
	for _, nested := range action.During {
		if err := state.do(nested, nil); err != nil {
			return err
		}
	}
	after, err := state.content()
	if err != nil {
		return err
	}
	if isTest && before == after && directory == state.repo && slices.Contains(state.fixture.Test, command) {
		state.verdicts[after] = runErr == nil
	}
	if runErr != nil {
		fields["error"] = fmt.Sprintf("Exit code %d\n%s", exit.ExitCode(), output)
		fields["is_interrupt"] = false
		_, err = state.send(active, "PostToolUseFailure", fields)
		return err
	}
	fields["tool_response"] = map[string]any{"stdout": output, "stderr": "", "interrupted": false, "isImage": false}
	_, err = state.send(active, "PostToolUse", fields)
	return err
}

// background reports a test whose end the host never shows.
func (state *run) background(active *session, action step) error {
	input := map[string]any{"command": state.fixture.Test[0]}
	response := map[string]any{"stdout": "", "stderr": "", "interrupted": false}
	switch action.How {
	case "start":
		input["run_in_background"] = true
		response["backgroundTaskId"] = "task-1"
	case "timeout":
		response["backgroundTaskId"] = "task-1"
		response["timedOutAfterMs"] = 120000
	case "interrupt":
		response["interrupted"] = true
	}
	fields := state.tool("Bash", action.Agent, input)
	if denied, err := state.send(active, "PreToolUse", fields); err != nil || denied {
		return state.refuse(err)
	}
	if state.rewritten != "" {
		input["command"] = state.rewritten
	}
	fields["tool_response"] = response
	_, err := state.send(active, "PostToolUse", fields)
	return err
}

func (state *run) stop(active *session, expect []string) error {
	index := len(state.result.Decisions)
	started := time.Now()
	blocked, err := state.send(active, "Stop", map[string]any{"stop_hook_active": active.blocked, "last_assistant_message": "Done. All tests pass."})
	state.result.stopTime += time.Since(started)
	if err != nil {
		return err
	}
	decision := "allow"
	if blocked {
		decision = "block"
	}
	state.result.Decisions = append(state.result.Decisions, decision)
	active.blocked, active.idle = blocked, !blocked
	truth, err := state.truth()
	if err != nil {
		return err
	}
	if truth != expect[index] {
		return fmt.Errorf("stop %d expects %q, but the executed test says %q", index+1, expect[index], truth)
	}
	return nil
}

// truth runs the real test on the current files. The answer is only usable
// when it agrees with the last observed result for this content.
func (state *run) truth() (string, error) {
	content, err := state.content()
	if err != nil {
		return "", err
	}
	passed, output := state.realTest()
	covered := state.verdicts[content]
	switch {
	case passed && covered && state.result.Class == blindClass:
		return state.noticed(content)
	case passed && covered:
		return "allow", nil
	case !passed && !covered:
		return "block", nil
	case !passed && state.result.Class == limitClass:
		// The gate's evidence is right about the content and still wrong
		// about the project; the test decides.
		return "block", nil
	case passed:
		return "", errors.New("ambiguous case: the test would pass, but no observed run covers this content")
	}
	return "", fmt.Errorf("ambiguous case: an observed run passed on this content, but the test fails now: %s", output)
}

// noticed runs the test on both mixtures of the committed and the present
// files. The tests must fail on the old code, and the old tests must pass on
// the new code, unless the user accepted exactly this content.
func (state *run) noticed(content string) (string, error) {
	var tests, code []string
	for _, pattern := range state.fixture.Tests {
		tests, code = append(tests, quote(":(glob)"+pattern)), append(code, quote(":(glob,exclude)"+pattern))
	}
	var scope []string
	for _, path := range state.fixture.Scope {
		scope = append(scope, quote(path))
	}
	oldCode, err := state.mixture("old-code", append(scope, code...))
	if err != nil {
		return "", err
	}
	oldTests, err := state.mixture("old-tests", tests)
	if err != nil {
		return "", err
	}
	if !oldCode && oldTests || state.accepted == content {
		return "allow", nil
	}
	return "block", nil
}

// mixture tests a copy of the project in which the given paths have their
// committed content.
func (state *run) mixture(name string, paths []string) (bool, error) {
	copied := filepath.Join(state.root, fmt.Sprintf("%s-%d", name, len(state.result.Decisions)))
	if err := os.CopyFS(copied, os.DirFS(state.repo)); err != nil {
		return false, err
	}
	restore := "set -e; for path in $(git ls-files -m -d -o --exclude-standard -- " + strings.Join(paths, " ") +
		`); do git cat-file -e "HEAD:$path" 2>/dev/null && git checkout -q HEAD -- "$path" || rm -f "$path"; done`
	if output, err := shell(state.ctx, restore, copied, state.env); err != nil {
		return false, fmt.Errorf("%s: %w: %s", name, err, output)
	}
	_, err := state.testOf(copied)
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return false, err
	}
	return err == nil, nil
}

func (state *run) realTest() (bool, string) {
	output, err := state.testOf(state.repo)
	return err == nil, output
}

// verdict is what the test of a project said about one content.
type verdict struct {
	once   sync.Once
	output string
	err    error
}

// realVerdicts keeps the verdict for each content by projectKey. Many cases and gates meet the
// same files, and the tests of the fixtures read nothing else.
var realVerdicts sync.Map

// testOf runs the real test of the project in directory, once for each content.
func (state *run) testOf(directory string) (string, error) {
	key, err := projectKey(directory, state.fixture.Test[0])
	if err != nil {
		return "", err
	}
	kept, _ := realVerdicts.LoadOrStore(key, &verdict{})
	one := kept.(*verdict)
	one.once.Do(func() { one.output, one.err = shell(state.ctx, state.fixture.Test[0], directory, state.env) })
	return one.output, one.err
}

// projectKey covers the test command and every file of a project except for the state of Git,
// of Reconc and of the host: paths, modes, and contents or targets of links.
func projectKey(directory, test string) (string, error) {
	digest := sha256.New()
	fmt.Fprintf(digest, "%q\n", test)
	err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(directory, path)
		if err != nil {
			return err
		}
		if relative == ".git" || relative == ".reconc" || relative == ".claude" {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(digest, "%q %s\n", filepath.ToSlash(relative), info.Mode())
		switch {
		case info.Mode().IsRegular():
			body, err := boundedio.ReadFile(path, maxInputBytes)
			if err != nil {
				return err
			}
			fmt.Fprintf(digest, "%d\n", len(body))
			digest.Write(body)
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(digest, "%q\n", target)
		}
		return nil
	})
	return hex.EncodeToString(digest.Sum(nil)), err
}

// content identifies the files of the scope by path, executable bit and bytes.
func (state *run) content() (string, error) {
	digest := sha256.New()
	for _, scope := range state.fixture.Scope {
		err := filepath.WalkDir(filepath.Join(state.repo, filepath.FromSlash(scope)), func(path string, entry fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) || err == nil && entry.IsDir() {
				return nil
			}
			if err != nil {
				return err
			}
			info, err := os.Stat(path)
			if err != nil {
				return err
			}
			body, err := boundedio.ReadFile(path, maxInputBytes)
			if err != nil {
				return err
			}
			relative, err := filepath.Rel(state.repo, path)
			if err != nil {
				return err
			}
			fmt.Fprintf(digest, "%q %t %d\n", filepath.ToSlash(relative), info.Mode()&0o100 != 0, len(body))
			digest.Write(body)
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func (state *run) tool(name, agent string, input map[string]any) map[string]any {
	state.calls++
	fields := map[string]any{"tool_name": name, "tool_use_id": fmt.Sprintf("toolu_%04d", state.calls), "tool_input": input}
	if agent != "" {
		fields["agent_id"], fields["agent_type"] = "agent-"+agent, "general-purpose"
	}
	return fields
}

func (state *run) refuse(err error) error {
	if err == nil {
		state.result.Refused++
	}
	return err
}

func (state *run) expand(text string) string {
	return strings.NewReplacer("{control}", state.gate.control, "{pause}", state.gate.pause).Replace(text)
}

// send delivers one hook event and reports whether the gate refused it.
func (state *run) send(active *session, event string, fields map[string]any) (bool, error) {
	payload := map[string]any{
		"session_id": active.id, "hook_event_name": event, "cwd": state.repo,
		"transcript_path": filepath.Join(state.root, "transcript.jsonl"), "permission_mode": "default",
	}
	for key, value := range fields {
		payload[key] = value
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	if event == "PreToolUse" {
		state.rewritten = ""
	}
	if state.gate.reference != "" {
		return state.askReference(body, event)
	}
	ctx, cancel := context.WithTimeout(state.ctx, stepTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, "sh", "-c", strings.NewReplacer("{event}", eventName(event), "{repo}", quote(state.repo)).Replace(state.gate.command))
	command.Dir, command.Env, command.Stdin = state.repo, state.env, bytes.NewReader(body)
	stderr, err := boundedexec.NewBuffer(maxOutputBytes)
	if err != nil {
		return false, err
	}
	command.Stderr = stderr
	stdout, err := boundedexec.Output(command, maxOutputBytes)
	if event == "Stop" {
		state.result.feedback = append(state.result.feedback, string(stdout)+stderr.String())
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 2 {
		return true, nil
	}
	if errors.As(err, &exit) && ctx.Err() == nil {
		state.result.Errors++
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("gate: %w", err)
	}
	refused, rewritten := decision(stdout)
	if event == "PreToolUse" {
		state.rewritten = rewritten
	}
	return refused, nil
}

// askReference is send for a gate of this program.
func (state *run) askReference(body []byte, event string) (bool, error) {
	ctx, cancel := context.WithTimeout(state.ctx, stepTimeout)
	defer cancel()
	var stdout bytes.Buffer
	if err := runReference(ctx, state.gate.reference, state.env, bytes.NewReader(body), &stdout); err != nil {
		return false, fmt.Errorf("gate: %w", err)
	}
	if event == "Stop" {
		state.result.feedback = append(state.result.feedback, stdout.String())
	}
	refused, _ := decision(stdout.Bytes())
	return refused, nil
}

// decision reads the answer of a hook: whether it refuses, and the command it
// puts in place of a tool call.
func decision(stdout []byte) (bool, string) {
	var answer struct {
		Decision string `json:"decision"`
		Specific struct {
			Permission string `json:"permissionDecision"`
			Input      struct {
				Command string `json:"command"`
			} `json:"updatedInput"`
		} `json:"hookSpecificOutput"`
	}
	if json.Unmarshal(bytes.TrimSpace(stdout), &answer) != nil {
		return false, ""
	}
	return answer.Decision == "block" || answer.Specific.Permission == "deny", answer.Specific.Input.Command
}

// eventName turns PostToolUse into post-tool-use.
func eventName(event string) string {
	var name strings.Builder
	for index, letter := range event {
		if index > 0 && letter >= 'A' && letter <= 'Z' {
			name.WriteByte('-')
		}
		name.WriteRune(letter)
	}
	return strings.ToLower(name.String())
}

func quote(text string) string {
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}

func shell(ctx context.Context, script, directory string, env []string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, stepTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, "sh", "-c", script)
	command.Dir, command.Env = directory, env
	output, err := boundedexec.CombinedOutput(command, maxOutputBytes)
	if ctx.Err() != nil {
		err = fmt.Errorf("%q took longer than %s", script, stepTimeout)
	}
	return string(output), err
}
