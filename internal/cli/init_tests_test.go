package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	reconbootstrap "reconc.dev/reconc/internal/bootstrap"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

// newInitLab is a repository that only `reconc init .` sets up.
func newInitLab(t *testing.T, files map[string]string, flags ...string) (*contentLab, string) {
	t.Helper()
	t.Setenv("RECONC_HOME", t.TempDir())
	t.Setenv(agentsession.StateRootEnv, filepath.Join(t.TempDir(), "state"))
	lab := &contentLab{t: t, repo: t.TempDir(), session: "one"}
	for path, body := range files {
		lab.write(path, body)
	}
	lab.write("README.md", "# project\n")
	lab.sh("mkdir .claude && git init -q && git config user.name t && git config user.email t@example.com && git config commit.gpgsign false && git add -A && git commit -qm base")
	output := lab.init(flags...)
	lab.sh("git add -A && git commit -qnm init")
	return lab, output
}

func (lab *contentLab) init(flags ...string) string {
	lab.t.Helper()
	var stdout, stderr bytes.Buffer
	if err := Run(append([]string{"init", lab.repo}, flags...), "test", &stdout, &stderr); err != nil {
		lab.t.Fatalf("init: %v\n%s%s", err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

func (lab *contentLab) policy() string {
	lab.t.Helper()
	body, err := os.ReadFile(filepath.Join(lab.repo, ".reconc.yml"))
	if err != nil {
		lab.t.Fatal(err)
	}
	return string(body)
}

const npmManifest = `{"name":"x","scripts":{"test":"node --test"}}`

func TestInitEnforcesTheProjectsTests(t *testing.T) {
	for _, test := range []struct {
		name, source string
		files        map[string]string
		commands     []string
	}{
		{"go", "a.go", map[string]string{"go.mod": "module x\n\ngo 1.24\n"}, []string{"go test ./...", "go test ./... -count=1"}},
		{"npm", "a.js", map[string]string{"package.json": npmManifest, "package-lock.json": "{}"}, []string{"npm test", "npm run test"}},
		{"pnpm", "a.ts", map[string]string{"package.json": npmManifest, "pnpm-lock.yaml": ""}, []string{"pnpm test", "pnpm run test"}},
		{"bun", "a.ts", map[string]string{"package.json": `{"scripts":{"test":"bun test"}}`, "bun.lock": ""}, []string{"bun run test", "bun test"}},
		{"pytest", "a.py", map[string]string{"pyproject.toml": "[tool.pytest.ini_options]\n"}, []string{"pytest", "python -m pytest"}},
		{"uv", "a.py", map[string]string{"pyproject.toml": "[tool.pytest.ini_options]\n", "uv.lock": ""}, []string{"uv run pytest", "pytest"}},
		{"cargo", "src/lib.rs", map[string]string{"Cargo.toml": "[package]\nname = \"x\"\n"}, []string{"cargo test"}},
		{"nested module", "web/a.ts", map[string]string{"web/package.json": npmManifest, "web/package-lock.json": "{}"}, []string{"cd web && npm test"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.files[test.source] = "base\n"
			lab, output := newInitLab(t, test.files)
			if lines := strings.Count(output, "\n"); lines > 12 || !strings.HasSuffix(output, "You are done. Start your agent.\n") || !strings.Contains(output, test.commands[0]) {
				t.Errorf("%d lines of output:\n%s", lines, output)
			}
			lab.start()
			lab.edit("README.md", "# changed\n")
			lab.expect(true)
			for index, command := range test.commands {
				lab.edit(test.source, strings.Repeat("broken\n", index+1))
				lab.hostRun(hostCall{command: command, failed: true})
				if stop := lab.stopText(); !strings.Contains(stop, `"block"`) || !strings.Contains(stop, strings.ReplaceAll(test.commands[0], "&", `\u0026`)) && !strings.Contains(stop, test.commands[0]) {
					t.Fatalf("Stop does not name the test command:\n%s", stop)
				}
				if text, done := lab.doneText(); done {
					t.Fatalf("done accepted broken tests:\n%s", text)
				}
				lab.hostRun(hostCall{command: command})
				lab.expect(true)
			}
		})
	}
}

func TestInitWithoutATestCommandSaysSo(t *testing.T) {
	for _, test := range []struct {
		name, reason string
		files        map[string]string
		flags        []string
	}{
		{"documentation only", "no test command detected", nil, nil},
		{"npm placeholder", "has no test script", map[string]string{"package.json": `{"scripts":{"test":"echo \"Error: no test specified\" && exit 1"}}`}, nil},
		{"two package managers", "several package managers: npm, yarn", map[string]string{"package.json": npmManifest, "package-lock.json": "{}", "yarn.lock": ""}, nil},
		{"declined by flag", "--no-tests", map[string]string{"go.mod": "module x\n"}, []string{"--no-tests"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			lab, output := newInitLab(t, test.files, test.flags...)
			if strings.Count(output, "Tests: ") != 1 || !strings.Contains(output, test.reason) {
				t.Errorf("output lacks one reason %q:\n%s", test.reason, output)
			}
			if strings.Contains(lab.policy(), reconbootstrap.TestRuleID) {
				t.Errorf("a rule was installed:\n%s", lab.policy())
			}
		})
	}
}

func TestInitKeepsTheTestRuleAcrossReruns(t *testing.T) {
	lab, _ := newInitLab(t, map[string]string{"go.mod": "module x\n"})
	before := lab.policy()
	if output := lab.init(); lab.policy() != before || !strings.Contains(output, "`go test ./...` must pass") {
		t.Fatalf("rerun is not idempotent:\n%s", output)
	}
	edited := strings.Replace(before, "go test ./...", "go test ./internal/...", 1)
	lab.write(".reconc.yml", edited)
	runInitLabCommand(t, "refresh", lab.repo)
	for range 2 {
		lab.init()
		if lab.policy() != edited {
			t.Fatalf("init changed an edited policy:\n%s", lab.policy())
		}
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"init", lab.repo, "--tests", "make check"}, "test", &stdout, &stderr); err == nil || lab.policy() != edited {
		t.Fatalf("--tests changed an existing policy: %v\n%s", err, lab.policy())
	}
}

func TestInitNamesTheCommandThatAddsTheRule(t *testing.T) {
	lab, _ := newInitLab(t, map[string]string{"go.mod": "module x\n"}, "--no-tests")
	if output := lab.init(); !strings.Contains(output, "reconc adopt . --apply --enforce") {
		t.Fatalf("no suggestion:\n%s", output)
	}
	runInitLabCommand(t, "adopt", lab.repo, "--apply", "--enforce")
	runInitLabCommand(t, "refresh", lab.repo)
	if policy := lab.policy(); strings.Count(policy, "id: tests-before-done") != 1 || strings.Contains(policy, "adopt-go-test") {
		t.Fatalf("adopted policy:\n%s", policy)
	}
	runInitLabCommand(t, "adopt", lab.repo, "--apply")
	if policy := lab.policy(); strings.Contains(policy, "adopt-go-test") {
		t.Fatalf("adopt added a second test rule:\n%s", policy)
	}
	lab.start()
	lab.edit("a.go", "package x\n")
	lab.expect(false)
	lab.hostRun(hostCall{command: "go test ./..."})
	lab.expect(true)
}

func TestInitUsesTheNamedTestCommand(t *testing.T) {
	lab, output := newInitLab(t, map[string]string{"go.mod": "module x\n"}, "--tests", "make check")
	if !strings.Contains(output, "`make check` must pass") || !strings.Contains(lab.policy(), `commands: ["make check"]`) {
		t.Fatalf("named command is not installed:\n%s\n%s", output, lab.policy())
	}
}

func runInitLabCommand(t *testing.T, args ...string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if err := Run(args, "test", &stdout, &stderr); err != nil {
		t.Fatalf("%v: %v\n%s%s", args, err, stdout.String(), stderr.String())
	}
}

func TestConfirmTestRules(t *testing.T) {
	rules := []reconbootstrap.TestRule{{ID: "tests-before-done", Commands: []string{"go test ./..."}}}
	for _, test := range []struct {
		answer string
		want   bool
	}{{"\n", true}, {"y\n", true}, {"YES\n", true}, {"", true}, {"n\n", false}, {"no\n", false}} {
		var output bytes.Buffer
		got, err := confirmTestRules(strings.NewReader(test.answer), &output, rules)
		if err != nil || got != test.want || output.String() != "Require `go test ./...` to pass before an agent may finish? [Y/n] " {
			t.Errorf("answer %q: %t %v %q", test.answer, got, err, output.String())
		}
	}
}

func TestOpenWarningsAreVisible(t *testing.T) {
	lab := newContentLabWithPolicy(t, `rules:
  - id: checked
    kind: require_command_success
    mode: warn
    when_paths: ["src/**"]
    commands: ["sh check.sh"]
    message: run the check
`)
	lab.edit("src/a.txt", "edited\n")
	if stop := lab.stopText(); !strings.Contains(stop, `"systemMessage"`) || !strings.Contains(stop, "1 open warning") || strings.Contains(stop, `"block"`) {
		t.Fatalf("Stop hides the warning:\n%s", stop)
	}
	if stop := lab.stopText(); strings.Contains(stop, "open warning") {
		t.Fatalf("Stop repeats the warning:\n%s", stop)
	}
	if text, done := lab.doneText(); !done || !strings.Contains(text, "warning: [checked] ") || strings.Count(text, "\n") != 2 {
		t.Fatalf("done=%t:\n%s", done, text)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"done", lab.repo, "--strict"}, "test", &stdout, &stderr); ExitCode(err) != 2 || !strings.Contains(stdout.String(), "sh check.sh") {
		t.Fatalf("done --strict: %v\n%s", err, stdout.String())
	}
	lab.bash(contentCheck, nil)
	runInitLabCommand(t, "done", lab.repo, "--strict")
}
