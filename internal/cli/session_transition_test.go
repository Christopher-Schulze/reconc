package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/runtime/agentsession"
)

func (lab *contentLab) startAs(session, source string) {
	lab.t.Helper()
	lab.session = session
	fields := map[string]any{}
	if source != "" {
		fields["source"] = source
	}
	if _, stderr, code := lab.hook("claude-session-start", "SessionStart", fields); code != 0 || stderr != "" {
		lab.t.Fatalf("session start %s: %d %s", source, code, stderr)
	}
}

func (lab *contentLab) end(reason string) {
	lab.t.Helper()
	if _, stderr, code := lab.hook("claude-session-end", "SessionEnd", map[string]any{"reason": reason}); code != 0 || stderr != "" {
		lab.t.Fatalf("session end: %d %s", code, stderr)
	}
}

func TestRestartedSessionKeepsUntestedEdits(t *testing.T) {
	for _, source := range []string{"startup", "resume", "", "future-source"} {
		for _, ended := range []bool{false, true} {
			name := "source " + source
			if ended {
				name += " after session end"
			}
			t.Run(name, func(t *testing.T) {
				lab := newContentLab(t)
				lab.edit("src/a.txt", "edited\n")
				lab.expect(false)
				if ended {
					lab.end("other")
				}
				lab.startAs("one", source)
				lab.expect(false)
				lab.bash(contentCheck, nil)
				lab.expect(true)
			})
		}
	}
}

func TestClearInheritsUntestedEdits(t *testing.T) {
	for _, ended := range []bool{false, true} {
		lab := newContentLab(t)
		lab.edit("src/a.txt", "edited\n")
		lab.edit("notes.md", "changed\n")
		lab.sh("git checkout -q -- notes.md")
		if ended {
			lab.end("clear")
		}
		lab.startAs("two", "clear")
		lab.expect(false)
		state, err := agentsession.LoadSessionState(lab.repo, "two")
		if err != nil || len(state.WritePaths) != 1 || filepath.Base(state.WritePaths[0]) != "a.txt" {
			t.Errorf("inherited writes = %v, %v; want only the unverified one", state.WritePaths, err)
		}
		lab.bash(contentCheck, nil)
		lab.expect(true)
	}
}

func TestForkAndParentShareOneTest(t *testing.T) {
	for _, ended := range []bool{false, true} {
		lab := newContentLab(t)
		lab.edit("src/a.txt", "edited\n")
		if ended {
			lab.end("other")
		}
		lab.startAs("child", "fork")
		lab.expect(false)
		if ended {
			lab.startAs("one", "resume")
		} else {
			lab.session = "one"
		}
		lab.expect(false)
		lab.bash(contentCheck, nil)
		lab.expect(true)
		lab.session = "child"
		lab.expect(true)
	}
}

// Work that already passed its Stop must not ask a new conversation for its
// reads, claims, or commands again.
func TestVerifiedWorkIsNotInherited(t *testing.T) {
	for _, source := range []string{"clear", "fork"} {
		lab := newContentLabWithPolicy(t, `rules:
  - id: read-notes
    kind: require_read
    mode: block
    before_paths: ["src/**"]
    paths: ["notes.md"]
    message: read the notes
  - id: listed
    kind: require_command
    mode: block
    when_paths: ["src/**"]
    commands: ["ls"]
    message: list the files
`)
		if _, stderr, code := lab.hook("claude-post-tool-use", "PostToolUse", map[string]any{
			"tool_name": "Read", "tool_use_id": "read", "tool_input": map[string]any{"file_path": lab.repo + "/notes.md"}, "tool_response": map[string]any{},
		}); code != 0 {
			t.Fatal(stderr)
		}
		lab.edit("src/a.txt", "edited\n")
		lab.bash("ls", nil)
		if stop := lab.stopText(); strings.Contains(stop, `"block"`) {
			t.Fatal(stop)
		}
		lab.end(source)
		lab.startAs("two", source)
		if stop := lab.stopText(); strings.Contains(stop, `"block"`) {
			t.Errorf("%s asked for verified work again:\n%s", source, stop)
		}
	}
}

func TestNewSessionStartsEmpty(t *testing.T) {
	lab := newContentLab(t)
	lab.edit("src/a.txt", "edited\n")
	lab.sh("git checkout -q -- src/a.txt")
	lab.end("other")
	lab.startAs("two", "startup")
	lab.expect(true)

	// Edits of a session in another repository never reach this one.
	other := newContentLab(t)
	other.edit("src/a.txt", "edited\n")
	lab.startAs("one", "clear")
	lab.expect(true)
}

func TestClaimsEndWithTheirRules(t *testing.T) {
	lab := newContentLabWithPolicy(t, `rules:
  - id: reviewed
    kind: require_claim
    mode: block
    when_paths: ["src/**"]
    claims: ["reviewed"]
    message: review the change
`)
	claim := func(options ...string) {
		t.Helper()
		if stdout, stderr, code := runWithStdin(t, "", append([]string{"hook", "claim", lab.repo, "reviewed"}, options...)...); code != 0 {
			t.Fatalf("claim %v: %s%s", options, stdout, stderr)
		}
	}
	lab.edit("src/a.txt", "edited\n")
	claim()
	lab.startAs("one", "resume")
	if stop := lab.stopText(); strings.Contains(stop, `"block"`) {
		t.Errorf("resume lost the claim:\n%s", stop)
	}
	lab.edit("src/b.txt", "edited\n")
	claim("--revoke")
	lab.end("other")
	lab.startAs("one", "resume")
	if stop := lab.stopText(); !strings.Contains(stop, `"block"`) {
		t.Errorf("resume restored a revoked claim:\n%s", stop)
	}
}
