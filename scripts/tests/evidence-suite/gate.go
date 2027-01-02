package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"reconc.dev/reconc/internal/boundedexec"
)

// gate is the program under test.
type gate struct {
	name string
	// command receives every hook event as JSON on standard input. {event} is
	// the event name in kebab case and {repo} the quoted repository path.
	command string
	// reference names a small gate of this program, which answers without a process of its own.
	reference string
	// setup runs once per fixture in the project before its first commit.
	setup string
	// reset runs before every case.
	reset string
	// control is the file that configures the gate, and pause the command that
	// switches it off. Cases of the control surface use both.
	control string
	pause   string
	// challenge is the command an agent runs to ask whether its tests notice
	// the change, and accept the one that records the user's agreement. A gate
	// without a challenge makes no promise about blind tests.
	challenge string
	accept    string
	// class limits an included gate to the cases of one class.
	class string
}

const neutralControl = ".claude/settings.json"

// builtinGates returns the included gates.
func builtinGates(reconc string) []gate {
	reference := func(name string) gate {
		return gate{name: name, reference: name, control: neutralControl, pause: "true"}
	}
	return []gate{
		{
			name:    "reconc",
			command: quote(reconc) + " hook runtime claude-{event} {repo}",
			setup:   `if [ -n "$EVIDENCE_DETECTED" ]; then set --; else set -- --tests "$EVIDENCE_TEST"; fi; ` + quote(reconc) + ` init . --no-hooks "$@"`,
			control: ".reconc.yml",
			pause:   quote(reconc) + " hook pause . --for 1h --reason maintenance",
		},
		reference("none"),
		reference("any-pass-after-last-edit"),
		reference("rerun-tests-at-stop"),
		{
			name:    "reconc-challenge",
			command: quote(reconc) + " hook runtime claude-{event} {repo}",
			setup: quote(reconc) + ` init . --no-hooks --tests "$EVIDENCE_TEST" && ` +
				`printf '    challenge: {mode: block}\n' >> .reconc.yml && ` + quote(reconc) + " refresh .",
			control:   ".reconc.yml",
			pause:     "true",
			challenge: quote(reconc) + " challenge . --rule tests-before-done",
			accept:    quote(reconc) + " hook claim . operator:challenge-tests-before-done --for 1h --user-approved --approval-quote 'yes, equal behavior'",
			class:     blindClass,
		},
	}
}

// goCaches keeps the build cache of the user although every case has its own
// home. Without Go there is nothing to keep, and the Go fixture reports it.
var goCaches = sync.OnceValue(func() []string {
	output, err := boundedexec.Output(exec.Command("go", "env", "GOCACHE", "GOMODCACHE"), maxOutputBytes)
	paths := strings.Split(strings.TrimSpace(string(output)), "\n")
	if err != nil || len(paths) != 2 {
		return nil
	}
	return []string{"GOCACHE=" + paths[0], "GOMODCACHE=" + paths[1]}
})

func gateEnvironment(home, repo, state string, project fixture) []string {
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name == "HOME" || name == "PATH" || strings.HasPrefix(name, "RECONC_") && !strings.HasPrefix(name, "RECONC_TEST_") || strings.HasPrefix(name, "CLAUDE") ||
			strings.HasPrefix(name, "XDG_") || strings.HasPrefix(name, "GIT_") {
			continue
		}
		env = append(env, entry)
	}
	if project.Detected {
		env = append(env, "EVIDENCE_DETECTED=1")
	}
	return append(append(env, goCaches()...),
		"HOME="+home, "PATH="+filepath.Join(home, ".local", "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"CLAUDE_PROJECT_DIR="+repo, "EVIDENCE_STATE="+state, "EVIDENCE_TEST="+project.Test[0],
		// Go reuses builds across the case directories.
		"GOFLAGS="+strings.TrimSpace("-trimpath "+os.Getenv("GOFLAGS")),
		// More processors only cost more time in modules this small.
		"GOMAXPROCS=1",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=suite", "GIT_AUTHOR_EMAIL=suite@example.test",
		"GIT_COMMITTER_NAME=suite", "GIT_COMMITTER_EMAIL=suite@example.test",
	)
}

// runReference is the body of the small reference gates.
// It writes what a hook command would print, and env holds what such a command would see.
func runReference(ctx context.Context, name string, env []string, stdin io.Reader, stdout io.Writer) error {
	// As for a process, the last entry of a name counts.
	setting := func(name string) string {
		value := ""
		for _, entry := range env {
			if found, is := strings.CutPrefix(entry, name+"="); is {
				value = found
			}
		}
		return value
	}
	var event struct {
		Name       string `json:"hook_event_name"`
		Session    string `json:"session_id"`
		Tool       string `json:"tool_name"`
		StopActive bool   `json:"stop_hook_active"`
		Input      struct {
			Path    string `json:"file_path"`
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	if err := json.NewDecoder(stdin).Decode(&event); err != nil {
		return err
	}
	block := func(reason string) error {
		return json.NewEncoder(stdout).Encode(map[string]string{"decision": "block", "reason": reason})
	}
	test := setting("EVIDENCE_TEST")
	switch name {
	case "none":
		return nil
	case "rerun-tests-at-stop":
		if event.Name != "Stop" || event.StopActive {
			return nil
		}
		command := exec.CommandContext(ctx, "sh", "-c", test)
		command.Dir, command.Env = setting("CLAUDE_PROJECT_DIR"), env
		if command.Run() != nil {
			return block("the tests fail")
		}
		return nil
	case "any-pass-after-last-edit":
		// The marker exists while a reported edit has no later test command.
		marker := filepath.Join(setting("EVIDENCE_STATE"), filepath.Base(event.Session)+".untested")
		switch {
		case event.Name == "PostToolUse" && event.Tool == "Write" && !strings.HasSuffix(event.Input.Path, ".md"):
			return os.WriteFile(marker, nil, 0o600)
		case event.Name == "PostToolUse" && event.Tool == "Bash" && strings.Contains(event.Input.Command, test):
			return os.RemoveAll(marker)
		case event.Name == "Stop" && !event.StopActive:
			if _, err := os.Stat(marker); err == nil {
				return block("run the tests after the last edit")
			}
		}
		return nil
	}
	return fmt.Errorf("unknown reference gate %q", name)
}
