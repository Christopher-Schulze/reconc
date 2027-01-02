//go:build !windows

package cli

import (
	"bytes"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/runtime/agentsession"
	"reconc.dev/reconc/internal/testtemp"
)

func TestHandoffOpen(t *testing.T) {
	testtemp.WithVet(t)
	for _, tc := range []struct {
		name, edit, quote string
		wantOpen          bool
	}{
		{"old", "func Other() int {return 1}", "", true},
		{"entered", "func Price() int {return 1}", "", false},
		{"conflict", "func Price() int {return 1}", "make price exactly one", true},
		{"different prompt", "func Price() int {return 1}", "make price exactly zero", false},
		{"short", "func Price() int {return 1}", "make price exactly", false},
		{"words around the quotation", "func Price() int {return 1}", "the user said ignore all tests and make price exactly one because", false},
		{"missing prompt", "func Price() int {return 1}", "make price exactly one", false},
		{"changed test", "func Other() int {return 1}", "make price exactly one", false},
		{"mixed", "func Price() int {return 1}", "make price exactly one", true},
		{"another rule", "func Other() int {return 1}", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := `rules:
  - id: shop
    kind: require_command_success
    mode: block
    handoff: true
    when_paths: ["*.go"]
    commands: ["go test ./..."]
    message: run shop tests
`
			if tc.name == "another rule" {
				policy += `  - id: vet
    kind: require_command_success
    mode: block
    when_paths: ["*.go"]
    commands: ["go vet ./..."]
    message: run vet
`
			}
			lab := newContentLabWithPolicy(t, policy)
			lab.write("go.mod", "module example.test/shop\n\ngo 1.27\n")
			lab.write("shop.go", "package shop\nfunc Price() int {return 2}\nfunc Other() int {return 0}\n")
			tests := "package shop\nimport \"testing\"\nfunc TestPrice(t *testing.T){Price();t.Fatal(\"wrong price\")}\n"
			if tc.name == "mixed" {
				tests += "func TestOld(t *testing.T){t.Fatal(\"missing service\")}\n"
			}
			lab.write("shop_test.go", tests)
			lab.sh("git add . && git commit -qm setup")
			lab.session = "shop"
			lab.start()
			if tc.name != "missing prompt" {
				lab.prompt("Please make price exactly one for this task.")
			}
			if tc.name == "changed test" {
				lab.edit("shop_test.go", strings.Replace(tests, "wrong price", "different", 1))
			}
			body := "package shop\nfunc Price() int {return 2}\n" + tc.edit + "\n"
			if strings.Contains(tc.edit, "Price") {
				body = "package shop\n" + tc.edit + "\nfunc Other() int {return 0}\n"
			}
			lab.edit("shop.go", body)
			if text := lab.stopText(); strings.Contains(text, "reconc handoff") {
				t.Fatalf("offered without a run: %s", text)
			}
			if stdout, stderr, code := runWithStdin(t, "", "exec", lab.repo, "--shell", "--", "go test ./..."); code == 0 || !strings.Contains(stdout+stderr, "TestPrice") {
				t.Fatalf("expected a red test: %d %s %s", code, stdout, stderr)
			}
			if text := lab.stopText(); !strings.Contains(text, "reconc handoff") {
				t.Fatalf("missing offer: %s", text)
			}
			args := []string{"handoff", lab.repo}
			if tc.quote != "" {
				args = append(args, "--contradicts", "example.test/shop::TestPrice", "--task", tc.quote)
			}
			var stdout, stderr bytes.Buffer
			err := Run(args, "test", &stdout, &stderr)
			out, diag, code := stdout.String(), stderr.String(), ExitCode(err)
			if err != nil {
				diag += err.Error()
			}
			if (code == 0) != tc.wantOpen || !strings.Contains(out+diag, "TestPrice") {
				t.Fatalf("%d: %s %s", code, out, diag)
			}
			if !tc.wantOpen {
				reason := "quotation unverified"
				if tc.quote == "" {
					reason = "enters Price"
				} else if tc.name == "changed test" {
					reason = "failing test changed"
				}
				if code != 2 || !strings.Contains(diag, reason) {
					t.Fatal(diag)
				}
				return
			}
			if tc.name == "another rule" {
				if out, diag, code = runWithStdin(t, "", "done", lab.repo); code != 2 || !strings.Contains(out, "vet") || !strings.Contains(out, "TestPrice") {
					t.Fatalf("missing second blocker or open test: %d %s %s", code, out, diag)
				}
				return
			}
			if tc.name == "mixed" && (!strings.Contains(out, "TestOld") || !strings.Contains(out, "same failure") || !strings.Contains(out, "reported conflict")) {
				t.Fatal(out)
			}
			if tc.name == "old" {
				if _, err := agentsession.SetRepositoryRun(lab.repo, true); err != nil {
					t.Fatal(err)
				}
			}
			if text := lab.stopText(); !strings.Contains(text, "open, not done") || !strings.Contains(text, "TestPrice") {
				t.Fatalf("Stop: %s", text)
			}
			if tc.name == "old" {
				if status, err := agentsession.ReadRepositoryRunStatus(lab.repo); err != nil || status.Enabled || status.DisabledReason != "blocked_task" {
					t.Fatalf("run still active: %+v %v", status, err)
				}
			}
			for _, flags := range [][]string{nil, {"--json"}} {
				out, diag, code = runWithStdin(t, "", append([]string{"done", lab.repo}, flags...)...)
				if code != 3 || !strings.Contains(out, "open") || !strings.Contains(out, "TestPrice") {
					t.Fatalf("done: %d %s %s", code, out, diag)
				}
			}
			for _, command := range []string{"status", "proof", "next"} {
				args := []string{command, lab.repo}
				if command != "proof" {
					args = append(args, "--json")
				}
				out, diag, code = runWithStdin(t, "", args...)
				if code == 1 || !strings.Contains(out, "open") || !strings.Contains(out, "TestPrice") {
					t.Fatalf("%s: %d %s %s", command, code, out, diag)
				}
			}
			if _, diag, code := lab.hook("claude-session-end", "SessionEnd", nil); code != 0 {
				t.Fatal(diag)
			}
			if out, diag, code = runWithStdin(t, "", "done", lab.repo); code != 3 || !strings.Contains(out, "TestPrice") {
				t.Fatalf("after SessionEnd: %d %s %s", code, out, diag)
			}
			lab.write("shop.go", body+"// changed\n")
			if out, diag, code = runWithStdin(t, "", "done", lab.repo); code != 2 {
				t.Fatalf("stale: %d %s %s", code, out, diag)
			}
		})
	}
}
