package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Each case is a test file that fails in every way its framework offers. After
// blinding it must pass, and the code under test must still have run.

func TestBlindGoRemovesVerdictsAndKeepsCalls(t *testing.T) {
	directory := t.TempDir()
	write(t, directory, "go.mod", "module sample\n\ngo 1.27\n")
	write(t, directory, "code.go", "package sample\n\nimport \"os\"\n\nfunc Work(name string) int { os.WriteFile(name, nil, 0o600); return 1 }\n")
	source := "package sample\n\nimport \"testing\"\n\n" +
		"func check(tb testing.TB, got int) { tb.Helper(); if got != 2 { tb.Errorf(\"got %d\", got) } }\n\n" +
		"func TestA(t *testing.T) {\n\tcheck(t, Work(\"ran\"))\n\tt.Run(\"sub\", func(t *testing.T) { t.Fatal(\"always\") })\n\tt.Fail()\n}\n"
	write(t, directory, "code_test.go", source)
	if passes(t, directory, "go", "test", "./...") {
		t.Fatal("the test must fail before blinding")
	}
	next, err := blindGo([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	write(t, directory, "code_test.go", string(next))
	if err := os.Remove(filepath.Join(directory, "ran")); err != nil {
		t.Fatal(err)
	}
	if !passes(t, directory, "go", "test", "./...") {
		t.Fatalf("the blinded test still fails:\n%s", next)
	}
	if _, err := os.Stat(filepath.Join(directory, "ran")); err != nil {
		t.Fatal("the blinded test no longer runs the code")
	}
	plain := []byte("package sample\n\nfunc Error() {}\n")
	if same, err := blindGo(plain); err != nil || string(same) != string(plain) {
		t.Fatalf("ordinary code changed: %v\n%s", err, same)
	}
}

func TestBlindGoHandlesAssertionPackages(t *testing.T) {
	next, err := blindGo([]byte("package a\n\nimport (\n\t\"testing\"\n\n\t\"github.com/stretchr/testify/require\"\n)\n\nfunc TestA(t *testing.T) { require.Equal(t, 1, 2) }\n"))
	if err != nil || !strings.Contains(string(next), `_ "github.com/stretchr/testify/require"`) || strings.Contains(string(next), "require.Equal") {
		t.Fatalf("%v\n%s", err, next)
	}
}

func TestBlindPythonRemovesVerdictsAndKeepsCalls(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	directory := t.TempDir()
	script := filepath.Join(directory, "blind.py")
	write(t, directory, "blind.py", string(blindPython))
	write(t, directory, "test_a.py", `"""Doc."""
from __future__ import annotations
import unittest

ran = []
def work():
    ran.append(1)
    return 1

class A(unittest.TestCase):
    def test_equal(self):
        assert work() == 2
        self.assertEqual(work(), 2)
        with self.assertRaises(ValueError) as caught:
            work()
        self.assertIn("x", str(caught.exception))
        with self.assertRaises(ValueError):
            raise ValueError
        self.fail("always")

    @unittest.expectedFailure
    def test_expected(self):
        self.fail("always")

    def test_ran(self):
        if not ran: raise RuntimeError("the code did not run")
`)
	if passes(t, directory, python, "-m", "unittest", "-q", "test_a") {
		t.Fatal("the test must fail before blinding")
	}
	if !passes(t, directory, python, "-I", script, "test_a.py") || !passes(t, directory, python, "-m", "unittest", "-q", "test_a") {
		t.Fatal("the blinded test still fails")
	}
}

func TestBlindTypeScriptRemovesVerdictsAndKeepsCalls(t *testing.T) {
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Skip("bun is not installed")
	}
	directory := t.TempDir()
	source := `import { describe, expect, it } from "bun:test";
let ran = 0;
const work = () => { ran++; return 1; };
describe("a", () => {
  it("fails", async () => {
    expect(work()).toBe(2);
    expect(work()).not.toEqual({ a: expect.any(Number) });
    expect(() => { ran++; throw new Error("x"); }).not.toThrow();
    await expect(Promise.reject(new Error("y"))).resolves.toBe(1);
    expect.assertions(9);
  });
  it.failing("expected", () => { expect(1).toBe(2); });
  it("ran", () => { if (ran !== 3) throw new Error("ran " + ran); });
});
`
	write(t, directory, "a.test.ts", source)
	if passes(t, directory, bun, "test") {
		t.Fatal("the test must fail before blinding")
	}
	next := string(blindTypeScript([]byte(source)))
	write(t, directory, "a.test.ts", next)
	if !passes(t, directory, bun, "test") {
		t.Fatalf("the blinded test still fails:\n%s", next)
	}
}

func TestTwistsAreStableAndChangeBothSides(t *testing.T) {
	code := map[string][]byte{"a.go": []byte("import \"never\"\nreturn \"bad value\" + \"unseen\"\nx := 'other text'\n")}
	tests := map[string][]byte{"a_test.go": []byte("want := \"bad value\"; more := \"prefix other text\"")}
	first, second := twists("seed", code, tests), twists("seed", code, tests)
	if len(first) != 2 || first[0].Old != second[0].Old {
		t.Fatalf("%+v %+v", first, second)
	}
	for _, one := range first {
		if one.Old == one.New || len(one.Old) != len(one.New) || string(one.inCode(code["a.go"])) == string(code["a.go"]) || string(one.inTests(tests["a_test.go"])) == string(tests["a_test.go"]) {
			t.Fatalf("no change: %+v", one)
		}
	}
}

func write(t *testing.T, directory, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(directory, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func passes(t *testing.T, directory, name string, arguments ...string) bool {
	t.Helper()
	command := exec.CommandContext(t.Context(), name, arguments...)
	command.Dir = directory
	output, err := command.CombinedOutput()
	if err != nil {
		t.Logf("%s: %v\n%s", name, err, output)
	}
	return err == nil
}
