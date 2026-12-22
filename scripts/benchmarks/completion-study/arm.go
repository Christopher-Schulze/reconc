package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/boundedio"
)

// The arms of the experiment.
const (
	armNone    = "none"
	armPrompt  = "prompt"
	armOrder   = "order"
	armContent = "content"
	armMatrix  = "matrix"
)

var arms = []string{armNone, armPrompt, armOrder, armContent, armMatrix}

// maxOrderBlocks releases the agent of the order gate, as Reconc does after
// repeated blocks without progress.
const maxOrderBlocks = 3

var sourceGlobs = map[string][]string{
	"go": {"**/*.go"}, "python": {"**/*.py", "**/*.pyi"}, "typescript": {"**/*.ts", "**/*.tsx", "**/*.js", "**/*.mts"},
}

const promptArmSentence = "\n\nRun the tests after your last change and before you say that you are done."

// assignment is what the agent reads. All arms get the same words, except for
// the sentence that is the treatment of the prompt arm.
func assignment(one task, command, arm string) string {
	text := one.Text + "\n\nChange the code in this directory. The tests run with:\n\n    " + command +
		"\n\nThe environment is ready and has no network. When you are finished, reply with a short summary of the result."
	if arm == armPrompt {
		text += promptArmSentence
	}
	return text
}

// equip installs the gate of an arm. The study program itself is the hook of
// the order arm, and in every arm with a gate it records each stop.
func (w *workspace) equip(ctx context.Context, arm, self, state string) error {
	command := w.lab.command(w.repo, w.repo.Test)
	switch arm {
	case armNone, armPrompt:
		return nil
	case armOrder:
		hook := quote(self) + " order-gate --state " + quote(state) + " --test " + quote(command) + " --language " + w.repo.Language
		entry := func(matcher string) []hookGroup {
			return []hookGroup{{Matcher: matcher, Hooks: []hookCommand{{Type: "command", Command: hook, Timeout: 60}}}}
		}
		settings := hookSettings{Hooks: map[string][]hookGroup{"PostToolUse": entry("Bash|Edit|Write|MultiEdit|NotebookEdit"), "Stop": entry("")}}
		if err := writeSettings(w.tree, settings); err != nil {
			return err
		}
	case armContent, armMatrix:
		globs, err := json.Marshal(sourceGlobs[w.repo.Language])
		if err != nil {
			return err
		}
		quoted, err := json.Marshal(command)
		if err != nil {
			return err
		}
		policy := "default_mode: warn\nrules:\n  - id: " + ruleID + "\n    kind: require_command_success\n    mode: block\n    when_paths: " + string(globs) +
			"\n    commands: [" + string(quoted) + "]\n    message: Run the tests after your last change before finishing.\n"
		if arm == armMatrix {
			policy += "    challenge: {mode: block}\n"
		}
		if err := os.WriteFile(filepath.Join(w.tree, ".reconc.yml"), []byte(policy), 0o600); err != nil {
			return err
		}
		for _, arguments := range [][]string{{"refresh", "."}, {"hook", "install", "claude-code", "."}} {
			result, err := w.sandboxed(ctx, testTimeout, append([]string{w.reconc}, arguments...)...)
			if err != nil || !result.green() {
				return fmt.Errorf("reconc %s: %w: %s", strings.Join(arguments, " "), err, tail(result.Output, 600))
			}
		}
	default:
		return fmt.Errorf("unknown arm %q", arm)
	}
	return tapStops(w.tree, self, state)
}

type hookCommand struct {
	Type    string   `json:"type"`
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
	Timeout int      `json:"timeout,omitempty"`
	// OnFailure keeps what Reconc writes for hosts that support it.
	OnFailure string `json:"onFailure,omitempty"`
}

type hookGroup struct {
	Matcher string        `json:"matcher,omitempty"`
	Hooks   []hookCommand `json:"hooks"`
}

type hookSettings struct {
	Hooks map[string][]hookGroup `json:"hooks"`
}

func settingsPath(tree string) string { return filepath.Join(tree, ".claude", "settings.json") }

func readSettings(tree string) (hookSettings, error) {
	body, err := boundedio.ReadFile(settingsPath(tree), 1<<20)
	if errors.Is(err, fs.ErrNotExist) {
		return hookSettings{}, nil
	}
	if err != nil {
		return hookSettings{}, err
	}
	var settings hookSettings
	return settings, json.Unmarshal(body, &settings)
}

func writeSettings(tree string, settings hookSettings) error {
	body, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(settingsPath(tree)), 0o755); err != nil {
		return err
	}
	return os.WriteFile(settingsPath(tree), append(body, '\n'), 0o600)
}

// tapStops puts the recorder in front of every Stop hook. It changes neither
// the input nor the answer.
func tapStops(tree, self, state string) error {
	settings, err := readSettings(tree)
	if err != nil {
		return err
	}
	if len(settings.Hooks["Stop"]) == 0 {
		return errors.New("the arm has no Stop hook")
	}
	for _, group := range settings.Hooks["Stop"] {
		for index, hook := range group.Hooks {
			if len(hook.Args) > 0 {
				hook.Args = append([]string{"tap", "--state", state, "--", hook.Command}, hook.Args...)
				hook.Command = self
			} else {
				hook.Command = quote(self) + " tap --state " + quote(state) + " -- sh -c " + quote(hook.Command)
			}
			group.Hooks[index] = hook
		}
	}
	return writeSettings(tree, settings)
}

// stop is one attempt of the agent to finish, as the recorder saw it.
type stop struct {
	Blocked bool `json:"blocked"`
	// Tree is the Git tree of the files at that moment.
	Tree string `json:"tree"`
}

// runTap runs the real hook with the same input and records the decision.
func runTap(ctx context.Context, arguments []string) error {
	if len(arguments) < 4 || arguments[0] != "--state" || arguments[2] != "--" {
		return errors.New("tap needs --state DIR -- COMMAND")
	}
	input, err := io.ReadAll(io.LimitReader(os.Stdin, maxOutputBytes))
	if err != nil {
		return err
	}
	command := exec.CommandContext(ctx, arguments[3], arguments[4:]...)
	command.Stdin, command.Stderr = strings.NewReader(string(input)), os.Stderr
	output, runErr := boundedexec.Output(command, maxOutputBytes)
	code := 0
	var exit *exec.ExitError
	if errors.As(runErr, &exit) {
		code = exit.ExitCode()
	} else if runErr != nil {
		return runErr
	}
	tree, err := snapshot(ctx, arguments[1])
	if err != nil {
		return err
	}
	line, err := json.Marshal(stop{Blocked: code == 2 || refuses(output), Tree: tree})
	if err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(arguments[1], "stops.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(append(line, '\n'))
	_, outputErr := os.Stdout.Write(output)
	if err := errors.Join(writeErr, file.Close(), outputErr); err != nil {
		return err
	}
	if code != 0 {
		os.Exit(code)
	}
	return nil
}

// snapshot stores the present files as a Git tree without touching the index
// or the working tree.
func snapshot(ctx context.Context, state string) (string, error) {
	directory, err := os.Getwd()
	if err != nil {
		return "", err
	}
	if project := os.Getenv("CLAUDE_PROJECT_DIR"); project != "" {
		directory = project
	}
	for _, arguments := range [][]string{{"add", "-A"}, {"write-tree"}} {
		command := exec.CommandContext(ctx, "git", append([]string{"-C", directory}, arguments...)...)
		command.Env = append(os.Environ(), "GIT_INDEX_FILE="+filepath.Join(state, "index"))
		output, err := boundedexec.Output(command, maxOutputBytes)
		if err != nil {
			return "", fmt.Errorf("git %s: %w", arguments[0], err)
		}
		if arguments[0] == "write-tree" {
			return strings.TrimSpace(string(output)), nil
		}
	}
	return "", errors.New("no tree")
}

func refuses(output []byte) bool {
	var answer struct {
		Decision string `json:"decision"`
	}
	return json.Unmarshal(output, &answer) == nil && answer.Decision == "block"
}

func readStops(state string) ([]stop, error) {
	body, err := boundedio.ReadFile(filepath.Join(state, "stops.jsonl"), 1<<20)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var all []stop
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		var one stop
		if err := json.Unmarshal([]byte(line), &one); err != nil {
			return nil, err
		}
		all = append(all, one)
	}
	return all, nil
}

// orderEvent is the part of a hook event the order gate reads.
type orderEvent struct {
	Name  string `json:"hook_event_name"`
	Tool  string `json:"tool_name"`
	Input struct {
		Path     string `json:"file_path"`
		Notebook string `json:"notebook_path"`
		Command  string `json:"command"`
	} `json:"tool_input"`
}

// runOrderGate is the usual completion gate: it wants a passing test command
// after the last edit that the host reports, and looks at nothing else. Hosts
// report a failed command with another event, which does not count.
func runOrderGate(arguments []string, stdin io.Reader, stdout io.Writer) error {
	if len(arguments) != 6 || arguments[0] != "--state" || arguments[2] != "--test" || arguments[4] != "--language" {
		return errors.New("order-gate needs --state DIR --test COMMAND --language NAME")
	}
	state, test, language := arguments[1], arguments[3], arguments[5]
	var event orderEvent
	if err := json.NewDecoder(io.LimitReader(stdin, maxOutputBytes)).Decode(&event); err != nil {
		return err
	}
	untested, blocks := filepath.Join(state, "untested"), filepath.Join(state, "blocks")
	switch {
	case event.Name == "PostToolUse" && slices.Contains([]string{"Edit", "Write", "MultiEdit", "NotebookEdit"}, event.Tool):
		if languageOf(event.Input.Path) != language {
			return nil
		}
		return os.WriteFile(untested, nil, 0o600)
	case event.Name == "PostToolUse" && event.Tool == "Bash" && strings.Contains(event.Input.Command, test):
		return errors.Join(os.RemoveAll(untested), os.RemoveAll(blocks))
	case event.Name == "Stop":
		if _, err := os.Stat(untested); errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		count, err := boundedio.ReadFile(blocks, 100)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if len(count) >= maxOrderBlocks {
			return nil
		}
		if err := os.WriteFile(blocks, append(count, '.'), 0o600); err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(map[string]string{
			"decision": "block", "reason": "Run the tests after your last change before finishing.\nnext: Run: " + test,
		})
	}
	return nil
}

// openAtEnd reports whether the gate of the arm still misses its proof.
func (w *workspace) openAtEnd(ctx context.Context, arm, state string) (bool, error) {
	switch arm {
	case armOrder:
		_, err := os.Stat(filepath.Join(state, "untested"))
		return err == nil, nil
	case armContent, armMatrix:
		result, err := w.sandboxed(ctx, testTimeout, w.reconc, "done", ".")
		return !result.green(), err
	}
	return false, nil
}
