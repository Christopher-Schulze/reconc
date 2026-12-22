package cli

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/runtime/agentsession"
)

func uncacheableStopPolicies() map[string]string {
	return map[string]string{
		"assurance": `rules:
  - id: checked
    kind: require_assurance
    mode: block
    when_paths: ["src/**"]
    message: run the check
    assurance:
      - id: live
        type: live_verification
        commands: ["sh check.sh"]
`,
		"script without cache inputs": `rules:
  - id: checked
    kind: require_script
    mode: block
    when_paths: ["src/**"]
    script: check.sh
    message: run the check
`,
		"templated path": `rules:
  - id: checked
    kind: all_of
    mode: block
    when_paths: ["src/{file}.txt"]
    message: keep the pair
    checks:
      - kind: require_fresh_file
        path: "src/{file}.txt"
        max_age_hours: 24
      - kind: require_command_success
        commands: ["sh check.sh"]
`,
	}
}

func (lab *contentLab) savedReport() string {
	lab.t.Helper()
	state, err := agentsession.LoadSessionState(lab.repo, lab.session)
	if err != nil {
		lab.t.Fatal(err)
	}
	return state.ReportPath
}

func TestDoneAfterAnyStop(t *testing.T) {
	for name, rules := range uncacheableStopPolicies() {
		for _, relative := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/relative=%t", name, relative), func(t *testing.T) {
				lab := newContentLabWithPolicy(t, rules)
				lab.relative = relative
				lab.edit("src/a.txt", "edited\n")
				lab.bash(contentCheck, nil)
				lab.expect(true)
				lab.expect(true)
			})
		}
	}
}

// A script that declares no inputs may answer differently at any time, also
// when the host reported the edited path as an absolute path.
func TestStopRunsAnUndeclaredScriptAgain(t *testing.T) {
	lab := newContentLabWithPolicy(t, uncacheableStopPolicies()["script without cache inputs"])
	lab.write(".gitignore", ".reconc/\nverdict\n")
	lab.write("check.sh", "#!/bin/sh\ntest ! -e verdict\n")
	lab.sh("git add -A && git commit -qm script")
	lab.edit("src/a.txt", "edited\n")
	lab.expect(true)
	lab.write("verdict", "no")
	lab.expect(false)
}

func TestChangedSessionReportIsDetectedAndRepaired(t *testing.T) {
	policies := uncacheableStopPolicies()
	policies["cacheable"] = ""
	for name, rules := range policies {
		for _, damage := range []string{"edited", "removed", "crashed before the state write"} {
			t.Run(name+"/"+damage, func(t *testing.T) {
				lab := newContentLab(t)
				if rules != "" {
					lab = newContentLabWithPolicy(t, rules)
				}
				lab.edit("src/a.txt", "edited\n")
				lab.bash(contentCheck, nil)
				lab.expect(true)
				path := lab.savedReport()
				body, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				switch damage {
				case "edited":
					err = os.WriteFile(path, []byte(strings.Replace(string(body), `"pass"`, `"warn"`, 1)), 0o600)
				case "removed":
					err = os.Remove(path)
				default:
					_, err = agentsession.MutateSessionState(lab.repo, lab.session, func(state agentsession.SessionState) agentsession.SessionState {
						state.SavedReportHash, state.StopPolicyReportHash = strings.Repeat("0", 64), ""
						return state
					})
				}
				if err != nil {
					t.Fatal(err)
				}
				text, done := lab.doneText()
				if done || !strings.Contains(text, "reconc check .") {
					t.Fatalf("changed report: done=%t:\n%s", done, text)
				}
				if stdout, stderr, code := runWithStdin(t, "", "check", lab.repo); code != 0 {
					t.Fatalf("check: %d %s %s", code, stdout, stderr)
				}
				if text, done := lab.doneText(); !done {
					t.Fatalf("the advised command did not repair the report:\n%s", text)
				}
			})
		}
	}
}

func TestSessionStateWithoutSavedReportHashRecovers(t *testing.T) {
	for name, rules := range uncacheableStopPolicies() {
		t.Run(name, func(t *testing.T) {
			lab := newContentLabWithPolicy(t, rules)
			lab.edit("src/a.txt", "edited\n")
			lab.bash(contentCheck, nil)
			lab.expect(true)
			if _, err := agentsession.MutateSessionState(lab.repo, lab.session, func(state agentsession.SessionState) agentsession.SessionState {
				state.SavedReportHash = ""
				return state
			}); err != nil {
				t.Fatal(err)
			}
			if _, done := lab.doneText(); done {
				t.Fatal("a report without any recorded hash was trusted")
			}
			if stdout, stderr, code := runWithStdin(t, "", "check", lab.repo); code != 0 {
				t.Fatalf("check: %d %s %s", code, stdout, stderr)
			}
			if text, done := lab.doneText(); !done {
				t.Fatalf("legacy state did not recover:\n%s", text)
			}
		})
	}
}
