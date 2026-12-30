//go:build !windows

package challengerun

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"reconc.dev/reconc/internal/testresult"
)

// A test can read the environment that called it. The repeats see the same.
func TestFailuresKeepTheEnvironment(t *testing.T) {
	for _, name := range []string{"CLAUDECODE", "AI_AGENT", "AGENT", "GITHUB_ACTIONS", "FORCE_COLOR", "GIT_AUTHOR_NAME"} {
		t.Setenv(name, "1")
	}
	t.Run("without NO_COLOR", func(t *testing.T) {
		// Setenv brings the value of the caller back afterwards.
		t.Setenv("NO_COLOR", "")
		if err := os.Unsetenv("NO_COLOR"); err != nil {
			t.Fatal(err)
		}
		expectSameEnvironment(t, "", false)
	})
	t.Run("with NO_COLOR", func(t *testing.T) {
		t.Setenv("NO_COLOR", "of the caller")
		expectSameEnvironment(t, "of the caller", true)
	})
}

func expectSameEnvironment(t *testing.T, noColor string, set bool) {
	t.Helper()
	goTests := fmt.Sprintf(`package v

import (
	"os"
	"testing"
)

func TestValue(t *testing.T) {
	for _, name := range []string{"CLAUDECODE", "AI_AGENT", "AGENT", "GITHUB_ACTIONS", "FORCE_COLOR", "GIT_AUTHOR_NAME"} {
		if os.Getenv(name) != "1" {
			t.Fatal("another environment")
		}
	}
	if value, set := os.LookupEnv("NO_COLOR"); value != %q || set != %t {
		t.Fatal("another environment")
	}
	if Value != 1 {
		t.Fatal("got", Value)
	}
}
`, noColor, set)
	want := map[string]wantRow{"TestValue": {"passed before", "", testresult.CannotTell}}
	p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": "package v\n\nconst Value = 1\n", "v_test.go": goTests})
	p.write(files{"v.go": "package v\n\nconst Value = 2\n"})
	expectRows(t, p.compare(t, "go test ./..."), false, "", want)

	expected := "undefined"
	if set {
		expected = strconv.Quote(noColor)
	}
	script := `
test("value", () => {
  for (const name of ["CLAUDECODE", "AI_AGENT", "AGENT", "GITHUB_ACTIONS", "FORCE_COLOR", "GIT_AUTHOR_NAME"])
    if (process.env[name] !== "1") throw new Error("another environment");
  if (process.env.NO_COLOR !== ` + expected + `) throw new Error("another environment");
  if (value !== 1) throw new Error("got " + value);
});
test("old", () => { throw new Error("old"); });
`
	want = map[string]wantRow{"value": {"did not fail before", "", testresult.CannotTell}, "old": {"", "unknown", testresult.Same}}
	packages := os.Getenv("RECONC_TEST_SCRIPT_RUNNERS")
	for _, tc := range []struct{ command, program, head string }{
		{"bun test", "bun", "import { test } from 'bun:test';\nimport { value } from './v.mjs';\n"},
		{"node --test", "node", "import { test } from 'node:test';\nimport { value } from './v.mjs';\n"},
		{"node_modules/.bin/vitest run", "", "import { test } from 'vitest';\nimport { value } from './v.mjs';\n"},
		{"node_modules/.bin/jest", "", "const { value } = require('./v.cjs');\n"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			if _, err := exec.LookPath(tc.program); tc.program != "" && err != nil {
				t.Skip(err)
			}
			if tc.program == "" && packages == "" {
				t.Skip("RECONC_TEST_SCRIPT_RUNNERS names no node_modules")
			}
			base := files{"v.mjs": "export const value = 1;\n", "v.cjs": "exports.value = 1;\n", "v.test.js": tc.head + script, ".gitignore": "node_modules\n", "package.json": "{\"private\":true,\"type\":\"module\"}\n"}
			if tc.command == "node_modules/.bin/jest" {
				base["package.json"] = "{\"private\":true}\n"
			}
			p := newProject(t, tc.command, base)
			if packages != "" {
				if err := os.Symlink(packages, filepath.Join(p.root, "node_modules")); err != nil {
					t.Fatal(err)
				}
			}
			p.write(files{"v.mjs": "export const value = 2;\n", "v.cjs": "exports.value = 2;\n"})
			expectRows(t, p.compare(t, tc.command), false, "", want)
		})
	}
}

// A test alone can fail in another way than among the tests before it.
func TestFailuresOfTheWholeRun(t *testing.T) {
	const chained = "package v\n\nimport \"testing\"\n\nvar price = 5\n\nfunc TestSetup(t *testing.T) { price = Value() }\n\nfunc TestPrice(t *testing.T) {\n\tif price != 1 {\n\t\tt.Fatalf(\"got %d\", price)\n\t}\n}\n"
	const red = "package v\n\nimport \"testing\"\n\nvar price = 5\n\nfunc TestSetup(t *testing.T) { price = Value() }\n\nfunc TestPrice(t *testing.T) { t.Fatalf(\"got %d\", price) }\n"
	value := func(n string) string {
		return "package v\n\nfunc Value() int { return " + n + " }\n\nfunc Other() int { return " + n + " }\n"
	}
	const others = "another failure when all tests ran together"
	for _, tc := range []struct {
		name, tests, fresh string
		clear              bool
		want               wantRow
	}{
		// The test before it leaves a value of the changed function behind.
		{"another value", red, value("2"), false, wantRow{others, "unknown Value", testresult.CannotTell}},
		{"passed before", chained, value("2"), false, wantRow{"passed before when all tests ran together", "unknown Value", testresult.CannotTell}},
		{"the same value", red, "package v\n\nfunc Value() int { return 1 }\n\nfunc Other() int { return 2 }\n", true, wantRow{"fails with another message when it runs alone", "not_seen", testresult.Same}},
	} {
		t.Run("go "+tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": value("1"), "v_test.go": tc.tests})
			p.write(files{"v.go": tc.fresh})
			expectRows(t, p.compare(t, "go test ./..."), tc.clear, "", map[string]wantRow{"TestPrice": tc.want})
		})
	}
	t.Run("pytest", func(t *testing.T) {
		t.Parallel()
		command := pytestCommand(t)
		p := newProject(t, command, files{"v.py": "def value():\n    return 1\n", "test_v.py": "import v\n\nprice = 5\n\ndef test_setup():\n    global price\n    price = v.value()\n\ndef test_price():\n    assert price == 1\n"})
		p.write(files{"v.py": "def value():\n    return 2\n"})
		expectRows(t, p.compare(t, command), false, "", map[string]wantRow{"test_price": {"passed before when all tests ran together", "unknown value", testresult.CannotTell}})
	})
	t.Run("behind a crash", func(t *testing.T) {
		t.Parallel()
		const tests = "package v\n\nimport \"testing\"\n\nfunc TestCrash(t *testing.T) { panic(\"old\") }\n\nfunc TestLater(t *testing.T) { t.Fatal(\"later\") }\n"
		p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": value("1"), "v_test.go": tests})
		p.write(files{"v.go": value("2")})
		expectRows(t, p.compare(t, "go test ./..."), true, "", map[string]wantRow{"TestCrash": {"", "not_seen", testresult.Same}, "TestLater": {"", "not_seen", testresult.Same}})
	})
}

// A failure that only one of the repeats shows is a gap in every runner.
func TestFailuresOnlyInARepeat(t *testing.T) {
	if _, err := exec.LookPath("bun"); err != nil {
		t.Skip(err)
	}
	// A third run happens only where the first two do not agree.
	for failing, message := range map[string]string{"2": "'old'", "3": "'run ' + n"} {
		t.Run(failing, func(t *testing.T) {
			t.Parallel()
			log := filepath.Join(t.TempDir(), "runs")
			p := newProject(t, "bun test", files{"v.js": "export const value = 1;\n", "package.json": "{}\n", "v.test.js": "import { test, expect } from 'bun:test';\nimport { appendFileSync, readFileSync } from 'node:fs';\nappendFileSync('" + log + "', 'x');\nconst n = readFileSync('" + log + "').length;\ntest('always', () => { throw new Error(" + message + "); });\ntest('sometimes', () => { expect(n).not.toBe(" + failing + "); });\n"})
			p.write(files{"v.js": "export const value = 2;\n"})
			want := map[string]wantRow{"always": {"", "", testresult.Same}}
			if failing == "3" {
				want["always"] = wantRow{"diagnostic varies across runs", "", testresult.CannotTell}
			}
			expectRows(t, p.compare(t, "bun test"), false, "v.test.js::sometimes: failed only in a repeat", want)
		})
	}
}

// Jest writes ./ before a file of the project root.
func TestJestFilesOfTheRoot(t *testing.T) {
	packages := os.Getenv("RECONC_TEST_SCRIPT_RUNNERS")
	if packages == "" {
		t.Skip("RECONC_TEST_SCRIPT_RUNNERS names no node_modules")
	}
	jest := func(t *testing.T, base, edit files) FailureReport {
		base[".gitignore"] = "node_modules\n"
		if base["package.json"] == "" {
			base["package.json"] = "{}\n"
		}
		p := newProject(t, "node_modules/.bin/jest", base)
		if err := os.Symlink(packages, filepath.Join(p.root, "node_modules")); err != nil {
			t.Fatal(err)
		}
		p.write(edit)
		return p.compare(t, "node_modules/.bin/jest")
	}
	const old, fresh = "module.exports = function rate() { return 1; };\n", "module.exports = function rate() { return 2; };\n"
	const charges = "const rate = require('./price');\ntest('charges', () => { rate(); throw new Error('failed'); });\n"
	for _, project := range []string{"{}\n", "{\"jest\":{\"displayName\":\"unit\"}}\n"} {
		t.Run(project, func(t *testing.T) {
			t.Parallel()
			report := jest(t, files{"price.js": old, "a.test.js": charges, "package.json": project}, files{"price.js": fresh})
			expectRows(t, report, false, "", map[string]wantRow{"charges": {"", "entered", testresult.Same}})
		})
	}
	t.Run("failing hook", func(t *testing.T) {
		t.Parallel()
		report := jest(t, files{"price.js": old, "a.test.js": "beforeAll(() => {\n  const text = 'a ) b';\n  throw new Error('setup ' + text);\n});\ntest('first', () => {});\ntest('second', () => {});\n"}, files{"price.js": fresh})
		if report.Clear() || !slices.Contains(report.Gaps, "a.test.js::first: failed in a hook around the tests") {
			t.Fatalf("%+v", report)
		}
	})
	t.Run("failing helper of a test", func(t *testing.T) {
		t.Parallel()
		report := jest(t, files{"price.js": old, "a.test.js": "beforeAll(() => {});\nconst check = () => { throw new Error('same'); };\ntest('first', () => check());\ntest('second', () => check());\n"}, files{"price.js": fresh})
		expectRows(t, report, true, "", map[string]wantRow{"first": {"", "not_seen", testresult.Same}, "second": {"", "not_seen", testresult.Same}})
	})
}

// The setting that names every Go test silences go vet, but not its findings.
func TestFailuresBesideAnotherCheck(t *testing.T) {
	const old = "package v\n\nimport \"testing\"\n\nfunc TestOld(t *testing.T) { t.Error(\"old\") }\n"
	const clean, wrong = "package v\n\nimport \"fmt\"\n\nfunc F() { fmt.Printf(\"%d\", 1) }\n", "package v\n\nimport \"fmt\"\n\nfunc F() { fmt.Printf(\"%d\", \"x\") }\n"
	for _, command := range []string{"go vet ./... && go test -vet=off ./...", "sh check.sh"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": clean, "v_test.go": old, "check.sh": "set -e\ngo vet ./...\ngo test -vet=off ./...\n"})
			p.write(files{"v.go": clean + "\nfunc G() {}\n"})
			expectRows(t, p.compare(t, command), true, "", map[string]wantRow{"TestOld": {"", "not_seen", testresult.Same}})
			p.write(files{"v.go": wrong})
			if report := p.compare(t, command); report.Clear() || !slices.Contains(report.Gaps, "go vet reports a problem") {
				t.Errorf("%+v", report)
			}
		})
	}
}
