package cli

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/runtime/agentsession"
)

func (lab *contentLab) prompt(text string) {
	lab.t.Helper()
	if _, stderr, code := lab.hook("claude-user-prompt-submit", "UserPromptSubmit", map[string]any{"prompt": text}); code != 0 {
		lab.t.Fatalf("prompt = %d: %s", code, stderr)
	}
}

// stopDecision runs one Stop and returns "block", "release", or "pass".
func (lab *contentLab) stopDecision(active bool) (string, string) {
	lab.t.Helper()
	stdout, stderr, code := lab.hook("claude-stop", "Stop", map[string]any{"stop_hook_active": active})
	switch {
	case code != 0:
		lab.t.Fatalf("stop = %d: %s", code, stderr)
	case strings.Contains(stdout, `"decision":"block"`):
		return "block", stdout
	case strings.Contains(stdout, agentsession.ReleaseNoticePrefix):
		return "release", stdout
	case stdout != "":
		lab.t.Fatalf("unexpected Stop output: %s", stdout)
	}
	return "pass", ""
}

func (lab *contentLab) expectStop(active bool, want string) string {
	lab.t.Helper()
	got, text := lab.stopDecision(active)
	if got != want {
		lab.t.Fatalf("stop = %s, want %s: %s", got, want, text)
	}
	return text
}

func TestEveryTurnWithNewUntestedWorkBlocks(t *testing.T) {
	lab := newContentLab(t)
	for turn := range 4 {
		lab.prompt("continue")
		lab.edit("src/a.txt", fmt.Sprintf("turn %d\n", turn))
		lab.expectStop(false, "block")
		notice := lab.expectStop(true, "release")
		if want := "Missing: " + contentCheck + " for 1 changed file."; !strings.Contains(notice, want) {
			t.Errorf("notice lacks %q: %s", want, notice)
		}
		if _, done := lab.doneText(); done {
			t.Error("done passes after a release without proof")
		}
		if stdout, _, _ := runWithStdin(t, "", "status", lab.repo); !strings.Contains(stdout, "released work without proof") {
			t.Errorf("status hides the release: %s", stdout)
		}
	}
	// A question about unchanged work is not held again.
	lab.prompt("what did you do?")
	lab.expectStop(false, "release")
	lab.bash(contentCheck, nil)
	lab.expectStop(false, "pass")
}

func TestEditsBeforeEveryStopEndAfterThreeBlocks(t *testing.T) {
	lab := newContentLab(t)
	lab.prompt("start")
	edit := 0
	stop := func(want string) {
		t.Helper()
		edit++
		lab.edit("src/a.txt", fmt.Sprintf("edit %d\n", edit))
		lab.expectStop(edit > 1, want)
	}
	for range 3 {
		stop("block")
		// Some hosts deliver the feedback as the next prompt.
		lab.prompt("reconc: blocking workflow requirements still remain before this session can stop.\nReport: x")
	}
	stop("release")
	stop("release")
	lab.prompt("next topic")
	stop("block")
}

func TestFailedRerunWithoutEditDoesNotHoldForever(t *testing.T) {
	lab := newContentLab(t)
	lab.prompt("start")
	lab.edit("src/a.txt", "edited\n")
	lab.expectStop(false, "block")
	lab.hostRun(hostCall{command: contentCheck, failed: true})
	lab.expectStop(true, "block")
	lab.hostRun(hostCall{command: contentCheck, failed: true})
	lab.expectStop(true, "release")
}

// TestStopNeverTrapsATurn checks random event sequences: a turn is held at most
// three times, unchanged work at most once, and no release is silent.
func TestStopNeverTrapsATurn(t *testing.T) {
	for seed := range int64(4) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			lab := newContentLab(t)
			random := rand.New(rand.NewSource(seed))
			lab.prompt("start")
			blocks, version, blockedVersion, tested := 0, 0, -1, true
			history := []string{}
			for range 40 {
				event := []string{"edit", "edit", "stop", "stop", "stop", "prompt", "test", "injected"}[random.Intn(8)]
				if event == "test" && random.Intn(3) > 0 {
					event = "stop"
				}
				history = append(history, event)
				switch event {
				case "edit":
					version++
					tested = false
					lab.edit("src/a.txt", fmt.Sprintf("version %d\n", version))
				case "test":
					tested = true
					lab.bash(contentCheck, nil)
				case "prompt":
					blocks = 0
					lab.prompt("next")
				case "injected":
					lab.prompt("reconc: same blocking workflow report still prevents this session from stopping.")
				case "stop":
					decision, _ := lab.stopDecision(random.Intn(2) == 0)
					want := "block"
					switch {
					case tested:
						want, blocks, blockedVersion = "pass", 0, -1
					case blocks == 3 || blockedVersion == version:
						want = "release"
					default:
						blocks, blockedVersion = blocks+1, version
					}
					if decision != want {
						t.Fatalf("stop = %s, want %s after %v", decision, want, history)
					}
				}
			}
		})
	}
}

func TestEveryHostBlocksThenReleasesVisibly(t *testing.T) {
	for _, host := range []struct{ event, fields, block string }{
		{"claude-stop", `"hook_event_name":"Stop"`, `"decision":"block"`},
		{"codex-stop", `"hook_event_name":"Stop"`, `"decision":"block"`},
		{"copilot-stop", `"hook_event_name":"Stop"`, `"decision":"block"`},
		{"cursor-stop", `"cursor_version":"3.5.17","hook_event_name":"stop"`, `"followup_message"`},
		{"opencode-stop", `"reconc_runtime":"opencode"`, `"decision":"block"`},
		{"kilo-stop", `"reconc_runtime":"kilo"`, `"decision":"block"`},
		{"devin-stop", `"hook_event_name":"Stop"`, `"decision":"block"`},
		{"antigravity-stop", `"hook_event_name":"Stop"`, `"decision":"continue"`},
		{"grok-stop", `"hookEventName":"stop"`, `"decision":"block"`},
		{"dsh-stop", `"hook_event_name":"agent/turn-stopping"`, `"decision":"block"`},
		{"pi-stop", `"hook_event_name":"agent_settled"`, `"decision":"block"`},
		{"zcode-stop", `"hook_event_name":"Stop"`, `"decision":"block"`},
		{"kimi-stop", `"hook_event_name":"Stop"`, "blocking workflow requirements"},
		{"omp-stop", `"hook_event_name":"session_stop"`, `"decision":"block"`},
	} {
		t.Run(host.event, func(t *testing.T) {
			lab := newContentLab(t)
			lab.edit("src/a.txt", "edited\n")
			payload := fmt.Sprintf(`{"session_id":"one","cwd":%q,"stop_hook_active":false,%s}`, lab.repo, host.fields)
			stdout, stderr, _ := runWithStdin(t, payload, "hook", "runtime", host.event, lab.repo)
			if !strings.Contains(stdout+stderr, host.block) {
				t.Fatalf("first Stop did not block: %s%s", stdout, stderr)
			}
			stdout, stderr, code := runWithStdin(t, payload, "hook", "runtime", host.event, lab.repo)
			if host.event == "omp-stop" {
				// Oh My Pi ends the loop with its own continuation cap.
				if !strings.Contains(stdout, host.block) {
					t.Fatalf("strict continuation released: %s%s", stdout, stderr)
				}
				return
			}
			if code != 0 || strings.Contains(stdout, host.block) || !strings.Contains(stdout+stderr, agentsession.ReleaseNoticePrefix) {
				t.Fatalf("repeated Stop = %d, want a visible release: %s%s", code, stdout, stderr)
			}
			if inBand := strings.Contains(stdout, `"systemMessage"`); inBand != (host.event == "claude-stop" || host.event == "codex-stop") {
				t.Errorf("systemMessage used = %t: %s", inBand, stdout)
			}
		})
	}
}
