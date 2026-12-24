package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/commandmeta"
)

func runSurface(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := Run(args, "test", &stdout, &stderr)
	return stdout.String(), err
}

func TestHelpLevelsMatchTheirSnapshots(t *testing.T) {
	for _, test := range []struct {
		snapshot string
		args     []string
	}{
		{snapshot: "help-everyday.txt", args: []string{"--help"}},
		{snapshot: "help-all.txt", args: []string{"help", "--all"}},
	} {
		t.Run(test.snapshot, func(t *testing.T) {
			got, err := runSurface(t, test.args...)
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(cliSourceFile("testdata", test.snapshot))
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("help differs from testdata/%s:\n%s", test.snapshot, got)
			}
		})
	}
}

func TestEverydayHelpStaysShortAndTruthful(t *testing.T) {
	got, err := runSurface(t)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if len(lines) > 25 {
		t.Fatalf("everyday help has %d lines", len(lines))
	}
	if last := lines[len(lines)-1]; !strings.Contains(last, "reconc help --all") {
		t.Fatalf("last line = %q", last)
	}
	for _, command := range commandmeta.Everyday() {
		if _, ok := commandmeta.Lookup(command.Name); !ok {
			t.Errorf("everyday help names the missing command %q", command.Name)
		}
	}
}

func TestHelpTextNamesOnlyExistingFlags(t *testing.T) {
	flagPattern := regexp.MustCompile(`--[a-z][a-z-]+`)
	for _, command := range commandmeta.All() {
		known := map[string]bool{"--help": true}
		var collect func([]commandmeta.Flag, []commandmeta.Subcommand)
		collect = func(flags []commandmeta.Flag, children []commandmeta.Subcommand) {
			for _, flag := range flags {
				known[flag.Name] = true
			}
			for _, child := range children {
				collect(child.Flags, child.Subcommands)
			}
		}
		collect(command.Flags, command.Subcommands)
		for _, match := range regexp.MustCompile("`reconc ([a-z-]+)[^`]*`").FindAllStringSubmatch(command.Details, -1) {
			other, ok := commandmeta.Lookup(match[1])
			if !ok {
				t.Errorf("%s help names the missing command %q", command.Name, match[1])
			}
			collect(other.Flags, other.Subcommands)
		}
		for _, flag := range flagPattern.FindAllString(command.Details+" "+command.Synopsis, -1) {
			if !known[flag] {
				t.Errorf("%s help names the missing flag %s", command.Name, flag)
			}
		}
	}
}

func TestHelpFlagAfterSeparatorBelongsToTheChild(t *testing.T) {
	t.Chdir(writeOpenRepository(t))
	got, err := runSurface(t, "exec", "--", "go", "help", "--help")
	if strings.Contains(got, "Usage: reconc") {
		t.Fatalf("reconc answered the child's help request: %s (%v)", got, err)
	}
}

// writeOpenRepository creates a repository with one unmet blocking rule.
func writeOpenRepository(t *testing.T) string {
	t.Helper()
	lab := newContentLabWithPolicy(t, "rules:\n  - id: tests-pass\n    kind: require_command_success\n    when_paths: ['**/*.go']\n    commands: ['go version']\n    mode: block\n    message: tests must pass\n")
	lab.write("sub/deep/a.go", "package a\n")
	return lab.repo
}

func TestAliasesGiveTheSameJSONAsTheirCanonicalCommand(t *testing.T) {
	repo := writeOpenRepository(t)
	timestamps := regexp.MustCompile(`\d{4}-\d\d-\d\dT[\d:.]+Z`)
	for _, test := range []struct{ alias, canonical []string }{
		{alias: []string{"fix", repo, "--json"}, canonical: []string{"next", repo, "--all", "--json"}},
		{alias: []string{"fix", repo}, canonical: []string{"next", "--all", repo}},
		{alias: []string{"start", repo, "--json"}, canonical: []string{"session-briefing", repo, "--audit", "--json"}},
		{alias: []string{"start", repo}, canonical: []string{"session-briefing", "--audit", repo}},
		{alias: []string{"compile", repo, "--json"}, canonical: []string{"refresh", repo, "--json"}},
	} {
		alias, aliasErr := runSurface(t, test.alias...)
		canonical, canonicalErr := runSurface(t, test.canonical...)
		if ExitCode(aliasErr) != ExitCode(canonicalErr) || alias == "" ||
			timestamps.ReplaceAllString(alias, "") != timestamps.ReplaceAllString(canonical, "") {
			t.Errorf("%v differs from %v:\n%s\n%s", test.alias, test.canonical, alias, canonical)
		}
	}
	briefing, err := runSurface(t, "session-briefing", repo, "--json")
	if err != nil || strings.Contains(briefing, "generated_at") {
		t.Fatalf("plain briefing carries audit fields: %v\n%s", err, briefing)
	}
}

func TestEverydayCommandsWorkFromASubdirectory(t *testing.T) {
	repo := writeOpenRepository(t)
	// A nested instruction file must not hide the repository's own policy.
	if err := os.WriteFile(filepath.Join(repo, "sub", "AGENTS.md"), []byte("# Notes for sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The first decision for a candidate adds a check that later ones lack.
	if _, err := runSurface(t, "done", repo); ExitCode(err) != 2 {
		t.Fatalf("done = %v, want a block", err)
	}
	for _, operand := range []string{"", "."} {
		answers := map[string][]string{}
		for _, directory := range []string{repo, filepath.Join(repo, "sub", "deep")} {
			t.Chdir(directory)
			for _, args := range [][]string{{"status", "--json"}, {"next", "--json"}, {"done", "--json"}, {"doctor", "--deep", "--json"}, {"run", "status", "--json"}, {"proof"}} {
				if operand != "" {
					args = append(args, operand)
				}
				output, err := runSurface(t, args...)
				var decoded map[string]any
				if decodeErr := json.Unmarshal([]byte(output), &decoded); decodeErr != nil {
					t.Fatalf("%v in %s: %v, %v\n%s", args, directory, err, decodeErr, output)
				}
				delete(decoded, "generated_at")
				comparable, marshalErr := json.Marshal(decoded)
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				answers[args[0]] = append(answers[args[0]], string(comparable))
			}
		}
		for command, answer := range answers {
			if command != "proof" && answer[0] != answer[1] {
				t.Errorf("%s %q differs in a subdirectory:\n%s\n%s", command, operand, answer[0], answer[1])
			}
		}
	}
	if _, err := runSurface(t, "exec", "--", "go", "version"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, "sub", "deep", ".reconc")); !os.IsNotExist(err) {
		t.Fatalf("a command left state in the subdirectory: %v", err)
	}
}

func TestInitWithoutAPathSetsUpTheWholeCheckout(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	lab := &contentLab{t: t, repo: t.TempDir(), session: "one"}
	lab.write("go.mod", "module lab\n\ngo 1.24\n")
	lab.write("sub/a.go", "package a\n")
	lab.sh("git init -q")
	t.Chdir(filepath.Join(lab.repo, "sub"))
	runInitLabCommand(t, "init", "--no-hooks", "--no-tests")
	if _, err := os.Stat(filepath.Join(lab.repo, ".reconc", "policy.lock.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(lab.repo, "sub", ".reconc")); !os.IsNotExist(err) {
		t.Fatalf("init set up the subdirectory: %v", err)
	}
}

func TestErrorsEndWithOneUsableStep(t *testing.T) {
	empty := t.TempDir()
	for _, test := range []struct {
		args []string
		want string
	}{
		{args: []string{"next", "--jsno"}, want: `did you mean "--json"?; run ` + "`reconc help next`"},
		{args: []string{"done", "--strct"}, want: `did you mean "--strict"?`},
		{args: []string{"task", "status", "--jason"}, want: "`reconc help task status`"},
		{args: []string{"status", "--zzzzzzzz"}, want: "\"--zzzzzzzz\"; run `reconc help status`"},
		{args: []string{"status", "a", "b"}, want: "`reconc help status`"},
		{args: []string{"check", empty}, want: "`reconc init`"},
		{args: []string{"audit", "tial"}, want: "`reconc help audit`"},
		{args: []string{"hook", "install", "claude"}, want: `"claude"; did you mean "claude-code"?; run ` + "`reconc help hook install`"},
		{args: []string{"hook", "uninstall", "copilot"}, want: `did you mean "github-copilot"?`},
		{args: []string{"hook", "generate", "codx"}, want: `did you mean "codex"?`},
		{args: []string{"hook", "install", "unheard"}, want: "claude-code codex"},
		{args: []string{"exec", "."}, want: "command required after --"},
	} {
		_, err := runSurface(t, test.args...)
		if ExitCode(err) != 1 || !strings.Contains(err.Error(), test.want) || strings.Count(err.Error(), "run `reconc ") != 1 {
			t.Errorf("%v: %v, want %s", test.args, err, test.want)
		}
	}
}

func TestAMistakeGetsTheAdviceThatRepairsIt(t *testing.T) {
	lab, _ := newInitLab(t, map[string]string{"go.mod": "module lab\n\ngo 1.24\n"}, "--no-hooks", "--tests", "go vet ./...")
	t.Chdir(lab.repo)
	expect := func(want string, args ...string) {
		t.Helper()
		output, err := runSurface(t, args...)
		if err != nil {
			output += err.Error()
		}
		if ExitCode(err) == 0 || !strings.Contains(output, want) {
			t.Fatalf("reconc %v: %v, want %q:\n%s", args, err, want, output)
		}
	}
	expect("`reconc exec -- go test ./...`", "exec", "go", "test", "./...")
	expect("`reconc exec --staged . -- go test ./...`", "exec", "--staged", ".", "go", "test", "./...")

	written, err := os.ReadFile(filepath.Join(lab.repo, ".reconc.yml"))
	if err != nil {
		t.Fatal(err)
	}
	policy := string(written)
	lab.write(".reconc.yml", policy+"\nrules: [\n")
	// A refresh cannot read the file either, so it is not the next step.
	expect("do: Fix the policy file named above, then run `reconc refresh .`", "next")
	expect("; fix it, then run `reconc refresh`", "check")
	expect("; fix it, then run `reconc refresh`", "refresh")
	lab.write(".reconc.yml", policy+"\n# changed\n")
	expect("do: Run `reconc refresh .`", "next")
}

func TestANormalSetupGivesNoWarning(t *testing.T) {
	lab, _ := newInitLab(t, map[string]string{"go.mod": "module lab\n\ngo 1.24\n"}, "--no-hooks", "--tests", "go vet ./...")
	t.Chdir(lab.repo)
	for _, command := range []string{"refresh", "doctor"} {
		output, err := runSurface(t, command)
		if err != nil || strings.Contains(output, "arnings (") {
			t.Fatalf("reconc %s: %v\n%s", command, err, output)
		}
	}
	// The machine-readable result keeps the complete list.
	if output, err := runSurface(t, "doctor", "--json"); err != nil || !strings.Contains(output, "no policy fragments discovered") {
		t.Fatalf("doctor --json: %v\n%s", err, output)
	}
	lab.write(".reconc.yaml", "default_mode: warn\n")
	if output, err := runSurface(t, "doctor"); err != nil || !strings.Contains(output, "warnings (1)") || !strings.Contains(output, "multiple compiler config files") {
		t.Fatalf("a real warning is lost: %v\n%s", err, output)
	}
}

func TestEachOutputOfTheFirstUseNamesTheNextCommand(t *testing.T) {
	lab, output := newInitLab(t, map[string]string{"go.mod": "module lab\n\ngo 1.24\n"}, "--no-hooks", "--tests", "go vet ./...")
	if !strings.Contains(output, "`reconc ") {
		t.Fatalf("init names no next command:\n%s", output)
	}
	t.Chdir(lab.repo)
	step := func(wantCode int, want string, args ...string) {
		t.Helper()
		output, err := runSurface(t, args...)
		if err != nil {
			output += err.Error()
		}
		if ExitCode(err) != wantCode || !strings.Contains(output, want) {
			t.Fatalf("reconc %v: exit %d, want %d and %q:\n%s", args, ExitCode(err), wantCode, want, output)
		}
	}
	lab.write("a.go", "package lab\n\nfunc A() int { return missing }\n")
	step(2, "reconc exec", "done")
	step(2, "reconc exec", "next")
	step(1, "fix the cause and run it again", "exec", "--", "go", "vet", "./...")
	step(2, "reconc exec", "next")
	lab.write("a.go", "package lab\n\nfunc A() int { return 1 }\n")
	step(0, "", "exec", "--", "go", "vet", "./...")
	step(0, "`reconc done`", "next")
	step(0, "done", "done")
}
