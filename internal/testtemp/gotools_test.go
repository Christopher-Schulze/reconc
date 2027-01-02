//go:build unix

package testtemp

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// toolsLab is a small program and the stand-in with an empty store.
type toolsLab struct {
	t                    *testing.T
	project, store, real string
}

// builtStandIn is the stand-in that the first lab built, and its store below the home directory.
var builtStandIn struct {
	store   string
	program []byte
}

func newToolsLab(t *testing.T) *toolsLab {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not installed")
	}
	for _, name := range []string{"GOPATH", "GOCACHE", "GOENV", "HOME", "XDG_CACHE_HOME", "PATH", RealToolsEnv, pytestEnv} {
		t.Setenv(name, os.Getenv(name))
	}
	if err := PinGoLocations(); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	if err := quietGo(home); err != nil {
		t.Fatal(err)
	}
	t.Setenv(RealToolsEnv, "")
	t.Setenv("CGO_ENABLED", "0")
	real, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	if builtStandIn.program != nil {
		// The first lab built it from the same source. Every other part of the store is new.
		store := filepath.Join(home, builtStandIn.store)
		if err := errors.Join(os.MkdirAll(store, 0o700), os.WriteFile(filepath.Join(store, "toolstore"), builtStandIn.program, 0o755)); err != nil {
			t.Fatal(err)
		}
	}
	if err := reuseGoTools(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	stores, err := filepath.Glob(filepath.Join(home, "Library", "Caches", "reconc-test-links", "*"))
	if err == nil && len(stores) == 0 {
		stores, err = filepath.Glob(filepath.Join(home, ".cache", "reconc-test-links", "*"))
	}
	if err != nil || len(stores) != 1 {
		t.Fatalf("stores %v: %v", stores, err)
	}
	if builtStandIn.program == nil {
		if builtStandIn.store, err = filepath.Rel(home, stores[0]); err != nil {
			t.Fatal(err)
		}
		if builtStandIn.program, err = os.ReadFile(filepath.Join(stores[0], "toolstore")); err != nil {
			t.Fatal(err)
		}
	}
	lab := &toolsLab{t: t, project: t.TempDir(), store: stores[0], real: real}
	lab.write("go.mod", "module lab\n\ngo 1.27\n")
	lab.write("main.go", "package main\n\nvar text = \"none\"\n\nfunc main() { println(text, value()) }\n")
	lab.write("value.go", "package main\n\nfunc value() int { return 1 }\n")
	return lab
}

func (lab *toolsLab) write(name, body string) {
	lab.t.Helper()
	if err := os.WriteFile(filepath.Join(lab.project, name), []byte(body), 0o644); err != nil {
		lab.t.Fatal(err)
	}
}

func (lab *toolsLab) build(program string, arguments ...string) (body []byte, output string) {
	lab.t.Helper()
	target := filepath.Join(lab.t.TempDir(), "program")
	command := exec.Command(program, append(append([]string{"build"}, arguments...), "-o", target, ".")...)
	command.Dir = lab.project
	if output, err := command.CombinedOutput(); err != nil {
		lab.t.Fatalf("build: %v\n%s", err, output)
	}
	ran, err := exec.Command(target).CombinedOutput()
	if err != nil {
		lab.t.Fatal(err)
	}
	if body, err = os.ReadFile(target); err != nil {
		lab.t.Fatal(err)
	}
	return body, strings.TrimSpace(string(ran))
}

func (lab *toolsLab) kept() []string {
	lab.t.Helper()
	kept, err := filepath.Glob(filepath.Join(lab.store, "link-*"))
	if err != nil {
		lab.t.Fatal(err)
	}
	return kept
}

func TestAKeptLinkIsTheProgramOfTheRealLinker(t *testing.T) {
	lab := newToolsLab(t)
	// Without the option a program names the directory of its Go installation.
	want, _ := lab.build(lab.real, "-trimpath")
	first, text := lab.build("go", "-trimpath")
	if !bytes.Equal(first, want) || text != "none 1" {
		t.Fatalf("the first link differs from the real one: %q", text)
	}
	if kept := lab.kept(); len(kept) != 1 {
		t.Fatalf("kept %v", kept)
	}
	// A linker that cannot run shows that the second program comes from the store.
	tools, err := filepath.Glob(filepath.Join(strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0], "..", "..", "go-program", "pkg", "tool", "*", "real"))
	if err != nil || len(tools) != 1 {
		t.Fatalf("real tools %v: %v", tools, err)
	}
	// go asks the linker for its version, so only what links has to fail.
	broken := t.TempDir()
	target, err := os.Readlink(tools[0])
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncase $1 in -V*) exec '" + filepath.Join(target, "link") + "' \"$@\" ;; esac\necho linked again >&2\nexit 1\n"
	if err := errors.Join(os.WriteFile(filepath.Join(broken, "link"), []byte(script), 0o755), os.Remove(tools[0]), os.Symlink(broken, tools[0])); err != nil {
		t.Fatal(err)
	}
	if again, _ := lab.build("go", "-trimpath"); !bytes.Equal(again, want) {
		t.Error("the kept program differs from the real one")
	}
	lab.write("value.go", "package main\n\nfunc value() int { return 2 }\n")
	command := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(t.TempDir(), "program"), ".")
	command.Dir = lab.project
	if output, err := command.CombinedOutput(); err == nil || !strings.Contains(string(output), "linked again") {
		t.Errorf("a changed package got an old program: %v %s", err, output)
	}
}

// Go has to find the stand-in for its linker on every system.
func TestGoUsesTheStandInOfItsLinker(t *testing.T) {
	newToolsLab(t)
	if mode, err := exec.Command("go", "env", "GOTELEMETRY").Output(); err != nil || strings.TrimSpace(string(mode)) != "off" {
		t.Errorf("go collects statistics in a home of a test: %s %v", mode, err)
	}
	output, err := exec.Command("go", "env", "GOROOT", "GOTOOLDIR").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	root, err := filepath.EvalSymlinks(filepath.Join(filepath.Dir(strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0]), "..", "go-program"))
	if err != nil {
		t.Fatal(err)
	}
	for _, place := range strings.Fields(string(output)) {
		if found, err := filepath.EvalSymlinks(place); err != nil || found != root && !strings.HasPrefix(found, root+string(filepath.Separator)) {
			t.Errorf("go uses %s, want %s: %v", found, root, err)
		}
	}
}

func TestEveryInputOfALinkCounts(t *testing.T) {
	lab := newToolsLab(t)
	for index, step := range []struct {
		value, flags, want string
	}{
		{"1", "", "none 1"}, {"2", "", "none 2"}, {"2", "-X=main.text=set", "set 2"}, {"2", "-X=main.text=other", "other 2"}, {"1", "", "none 1"},
	} {
		lab.write("value.go", "package main\n\nfunc value() int { return "+step.value+" }\n")
		if _, got := lab.build("go", "-ldflags="+step.flags); got != step.want {
			t.Errorf("step %d: %q, want %q", index, got, step.want)
		}
	}
	if kept := lab.kept(); len(kept) != 4 {
		t.Errorf("kept %d programs, want 4", len(kept))
	}
}

func TestADamagedStoreOnlyCostsTheLink(t *testing.T) {
	lab := newToolsLab(t)
	lab.build("go")
	for name, damage := range map[string]func(string) error{
		"changed":   func(kept string) error { return os.WriteFile(kept, bytes.Repeat([]byte("x"), 4096), 0o600) },
		"cut off":   func(kept string) error { return os.Truncate(kept, 4096) },
		"empty":     func(kept string) error { return os.Truncate(kept, 0) },
		"directory": func(kept string) error { return errors.Join(os.Remove(kept), os.Mkdir(kept, 0o700)) },
	} {
		kept := lab.kept()
		if len(kept) != 1 {
			t.Fatalf("%s: kept %v", name, kept)
		}
		if err := damage(kept[0]); err != nil {
			t.Fatal(err)
		}
		if _, got := lab.build("go"); got != "none 1" {
			t.Errorf("%s: got %q", name, got)
		}
		if err := os.RemoveAll(kept[0]); err != nil {
			t.Fatal(err)
		}
		lab.build("go")
	}
}

// Somebody can empty the caches of the user at any time.
func TestAStoreThatVanishesOnlyCostsTheAnswers(t *testing.T) {
	lab := newAnswersLab(t)
	lab.expect("first", 0, "ok", "test", "./...")
	if err := os.RemoveAll(filepath.Dir(lab.store)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		command := exec.Command("go", "test", "./...")
		command.Dir = lab.project
		if output, err := command.CombinedOutput(); err != nil || !strings.HasPrefix(string(output), "ok") {
			t.Fatalf("%v: %s", err, output)
		}
	}
	before := usedStore
	usedStore = lab.store
	defer func() { usedStore = before }()
	if err := boundStore(); err != nil {
		t.Errorf("the missing store is an error: %v", err)
	}
}

func TestRealToolsStayOnRequest(t *testing.T) {
	t.Setenv("PATH", os.Getenv("PATH"))
	t.Setenv(RealToolsEnv, "1")
	before, root := os.Getenv("PATH"), t.TempDir()
	if err := reuseGoTools(root); err != nil || os.Getenv("PATH") != before {
		t.Fatalf("PATH changed: %v", err)
	}
}

func TestOneRootForEachRunOfAPackage(t *testing.T) {
	parent := t.TempDir()
	first, release, err := claimRoot(parent, "internal-x")
	if err != nil {
		t.Fatal(err)
	}
	second, releaseSecond, err := claimRoot(parent, "internal-x")
	if err != nil || first == second {
		t.Fatalf("two runs share %s: %v", first, err)
	}
	if err := errors.Join(os.WriteFile(filepath.Join(first, "left"), nil, 0o600), os.Mkdir(filepath.Join(first, "closed"), 0o500), release()); err != nil {
		t.Fatal(err)
	}
	if exists(first) {
		t.Error("the root stays behind")
	}
	// What an aborted run left is gone in the next one, and the place is the same.
	if err := errors.Join(os.Mkdir(first, 0o700), os.WriteFile(filepath.Join(first, "left"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	again, release, err := claimRoot(parent, "internal-x")
	if err != nil || again != first || exists(filepath.Join(again, "left")) {
		t.Fatalf("the next run got %s, want an empty %s: %v", again, first, err)
	}
	if err := errors.Join(release(), releaseSecond()); err != nil {
		t.Fatal(err)
	}
}

// answersLab is a module whose tests only compute, with the stand-in for go before it.
type answersLab struct {
	*toolsLab
	log string
}

func newAnswersLab(t *testing.T) *answersLab {
	t.Helper()
	lab := &answersLab{toolsLab: newToolsLab(t)}
	lab.log = filepath.Join(lab.store, "log")
	for _, name := range []string{"main.go", "value.go"} {
		if err := os.Remove(filepath.Join(lab.project, name)); err != nil {
			t.Fatal(err)
		}
	}
	lab.write("price.go", "package lab\n\nfunc Price() int { return 1 }\n")
	lab.write("price_test.go", "package lab\n\nimport \"testing\"\n\nfunc TestPrice(t *testing.T) {\n\tif Price() != 1 {\n\t\tt.Fatal(\"price\", Price())\n\t}\n}\n")
	t.Setenv("GOFLAGS", "-count=1")
	return lab
}

// run returns the exit code, the output and how the stand-in answered: first, answer, or real
// and why.
func (lab *answersLab) run(program string, arguments ...string) (code int, output, how string) {
	lab.t.Helper()
	if err := os.WriteFile(lab.log, nil, 0o600); err != nil {
		lab.t.Fatal(err)
	}
	command := exec.Command(program, arguments...)
	command.Dir = lab.project
	body, err := command.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		lab.t.Fatal(err)
	}
	line, err := os.ReadFile(lab.log)
	if err != nil {
		lab.t.Fatal(err)
	}
	how, _, _ = strings.Cut(string(line), "\t")
	return command.ProcessState.ExitCode(), string(body), how
}

func (lab *answersLab) expect(how string, code int, text string, arguments ...string) {
	lab.t.Helper()
	lab.expectFrom("go", how, code, text, arguments...)
}

func (lab *answersLab) expectFrom(program, how string, code int, text string, arguments ...string) {
	lab.t.Helper()
	gotCode, output, got := lab.run(program, arguments...)
	if got != how || gotCode != code || !strings.Contains(output, text) {
		lab.t.Errorf("%s %q: %s, exit %d, want %s, exit %d, %q\n%s", program, arguments, got, gotCode, how, code, text, output)
	}
}

func TestAnAnswerHoldsForTheSameCallOnly(t *testing.T) {
	lab := newAnswersLab(t)
	lab.expect("first", 0, "ok", "test", "./...")
	lab.expect("answer", 0, "ok", "test", "./...")
	// Every one of these is another question.
	lab.expect("first", 0, "", "vet", "./...")
	lab.expect("first", 0, "ok", "test", ".")
	lab.expect("first", 0, "--- PASS: TestPrice", "test", "-v", "./...")
	lab.expect("first", 0, "ok", "test", "-trimpath", "./...")
	lab.expect("answer", 0, "ok", "test", "-trimpath", "./...")
	lab.expect("first", 0, "no tests to run", "test", "-run", "TestOther", "./...")
	lab.expect("first", 0, "no tests to run", "test", "-run=TestNone", "./...")
	t.Setenv("GOFLAGS", "-count=1 -v")
	lab.expect("first", 0, "--- PASS: TestPrice", "test", "./...")
	t.Setenv("GOFLAGS", "-count=1")
	// What make hands on is no setting of a tool.
	t.Setenv("GO", "go")
	t.Setenv("MAKEFLAGS", "w")
	lab.expect("answer", 0, "ok", "test", "./...")
	t.Setenv("GODEBUG", "gotypesalias=1")
	lab.expect("first", 0, "ok", "test", "./...")
	t.Setenv("GODEBUG", "")
	price, err := os.ReadFile(filepath.Join(lab.project, "price.go"))
	if err != nil {
		t.Fatal(err)
	}
	lab.write("price.go", strings.Replace(string(price), "return 1", "return 2", 1))
	lab.expect("first", 1, "price 2", "test", "./...")
	lab.expect("answer", 1, "price 2", "test", "./...")
	lab.write("price.go", strings.Replace(string(price), "return 1", "return missing", 1))
	lab.expect("first", 1, "undefined: missing", "test", "./...")
	lab.expect("first", 1, "undefined: missing", "vet", "./...")
	lab.write("price.go", string(price))
	lab.write("notes.txt", "one more file\n")
	lab.expect("first", 0, "ok", "test", "./...")
	// Nothing of a file that does not parse runs.
	lab.write("broken.go", "package lab\n\nimport \"os\"\n\nfunc (\n")
	lab.expect("first", 1, "syntax error", "test", "./...")
	lab.expect("answer", 1, "syntax error", "test", "./...")
	if err := os.Remove(filepath.Join(lab.project, "broken.go")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFLAGS", "")
	lab.expect("first", 0, "ok", "test", "./...")
	lab.expect("answer", 0, "ok", "test", "./...")
}

func TestOnlyAComputationHasAnAnswer(t *testing.T) {
	lab := newAnswersLab(t)
	test := func(imports, body string) string {
		return "package lab\n\nimport (\n" + imports + "\t\"testing\"\n)\n\nfunc TestOther(t *testing.T) {\n" + body + "\n}\n"
	}
	for name, tc := range map[string]struct {
		file, body, how string
		code            int
		arguments       []string
	}{
		"a clock":              {"other_test.go", test("\t\"time\"\n", "\t_ = time.Now()"), "real: import time", 0, nil},
		"a file elsewhere":     {"other_test.go", test("\t\"os\"\n", "\t_, _ = os.ReadFile(\"../x\")"), "real: import os", 0, nil},
		"a hidden file":        {"other_test.go", test("\t\"os\"\n", "\t_, _ = os.ReadFile(\".git/HEAD\")"), "real: import os", 0, nil},
		"a file with any name": {"other_test.go", test("\t\"os\"\n", "\tname := \"x\"\n\t_, _ = os.ReadFile(name)"), "real: import os", 0, nil},
		"a written file":       {"other_test.go", test("\t\"os\"\n", "\t_, _ = os.ReadFile(\"x\")\n\t_ = os.Remove(\"x\")"), "real: import os", 0, nil},
		"reading as a value":   {"other_test.go", test("\t\"os\"\n", "\tread := os.ReadFile\n\t_, _ = read(\"x\")"), "real: import os", 0, nil},
		"another name of os":   {"other_test.go", test("\tsystem \"os\"\n", "\t_, _ = system.ReadFile(\"x\")"), "real: import os", 0, nil},
		"a program":            {"other_test.go", test("\t\"os/exec\"\n", "\t_ = exec.Command(\"true\").Run()"), "real: import os/exec", 0, nil},
		"chance":               {"other_test.go", test("\t\"math/rand\"\n", "\t_ = rand.Int()"), "real: import math/rand", 0, nil},
		"a goroutine":          {"other_test.go", test("", "\tdone := make(chan bool)\n\tgo func() { done <- true }()\n\t<-done"), "real: source other_test.go", 0, nil},
		"tests side by side":   {"other_test.go", test("", "\tt.Parallel()"), "real: source other_test.go", 0, nil},
		"an address":           {"other_test.go", test("", "\tt.Logf(\"%p\", t)"), "real: source other_test.go", 0, nil},
		"a file of its own":    {"other_test.go", test("", "\t_ = t.TempDir()"), "real: source other_test.go", 0, nil},
		"code in the package":  {"clock.go", "package lab\n\nimport \"time\"\n\nvar Started = time.Now()\n", "real: import time", 0, nil},
		"another tag":          {"clock.go", "//go:build never\n\npackage lab\n\nimport \"time\"\n\nvar Started = time.Now()\n", "real: import time", 0, nil},
		"assembly":             {"add.s", "\n", "real: no Go source add.s", 0, nil},
		"an unknown flag":      {"other.txt", "\n", "real: flag -race=false", 0, []string{"test", "-race=false", "./..."}},
		"a package elsewhere":  {"other.txt", "\n", "real: package ../x", 1, []string{"test", "../x"}},
		"another command":      {"other.txt", "\n", "real: command", 0, []string{"list", "./..."}},
		"a module of somebody": {"go.mod", "module lab\n\ngo 1.27\n\nrequire example.test/x v1.0.0\n", "real: module example.test/x", 0, nil},
		"a module outside":     {"go.mod", "module lab\n\ngo 1.27\n\nrequire example.test/x v1.0.0\n\nreplace example.test/x => ../x\n", "real: go.mod replace", 0, nil},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(lab.project, tc.file)
			before, err := os.ReadFile(path)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			existed := err == nil
			lab.write(tc.file, tc.body)
			arguments := tc.arguments
			if arguments == nil {
				arguments = []string{"test", "./..."}
			}
			lab.expect(tc.how, tc.code, "", arguments...)
			if existed {
				lab.write(tc.file, string(before))
			} else if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		})
	}
	lab.expect("first", 0, "ok", "test", "./...")
}

func TestAnAnswerKeepsBothOutputsApart(t *testing.T) {
	lab := newAnswersLab(t)
	lab.write("price.go", "package lab\n\nfunc Price() int { return missing }\n")
	for range 2 {
		var stdout, stderr bytes.Buffer
		command := exec.Command("go", "test", "./...")
		command.Dir, command.Stdout, command.Stderr = lab.project, &stdout, &stderr
		if err := command.Run(); err == nil || !strings.Contains(stdout.String(), "FAIL") || strings.Contains(stdout.String(), "undefined") || !strings.Contains(stderr.String(), "undefined: missing") {
			t.Errorf("%v\nstdout %s\nstderr %s", err, stdout.String(), stderr.String())
		}
	}
}

// Compiling runs nothing, so what the code does is no reason. The program itself runs.
func TestAnAnswerBringsItsProgram(t *testing.T) {
	lab := newAnswersLab(t)
	lab.write("clock_test.go", "package lab\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestFile(t *testing.T) {\n\tif _, err := os.Stat(\"missing\"); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n")
	program := filepath.Join(lab.project, "t.out")
	for _, how := range []string{"first", "answer"} {
		lab.expect(how, 0, "", "test", "-c", "-o", "t.out", ".")
		command := exec.Command(program)
		command.Dir = lab.project
		if output, err := command.CombinedOutput(); err == nil || !strings.Contains(string(output), "missing") {
			t.Errorf("%s: %v %s", how, err, output)
		}
		if err := os.WriteFile(program, []byte("old"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	lab.expect("real: flag -o", 0, "", "test", "-c", "-o", filepath.Join(t.TempDir(), "t.out"), ".")
}

// A build cache that somebody empties makes a build fail that is right.
func TestAFailureOfTheMachineIsNoAnswer(t *testing.T) {
	lab := newAnswersLab(t)
	// bin is a link to the programs of the machine. Only the link gives way to a directory of
	// the test, and nothing behind it changes.
	bin := filepath.Join(strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0], "..", "..", "go-program", "bin")
	installed, err := os.Readlink(bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(bin), os.Mkdir(bin, 0o700)); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(installed, "go")
	replace := func(script string) {
		if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, failure := range []string{"could not import fmt (open /caches/go-build/ab/cd-d: no such file or directory)", "write t.out: no space left on device", "signal: killed",
		"../../go-program/src/context/context.go:65:2: package time is not in std (/tests/go-program/src/time)\nFAIL\tlab [setup failed]", "FAIL\tlab [build failed]"} {
		replace("echo '" + failure + "'; exit 1")
		for range 2 {
			lab.expect("first", 1, failure, "test", "./...")
		}
	}
	replace("exec '" + program + "' \"$@\"")
	lab.expect("first", 0, "ok", "test", "./...")
	lab.expect("answer", 0, "ok", "test", "./...")
}

// A build that fails has an answer only if every message is about a line of the project.
func TestABuildThatFailsNamesTheProject(t *testing.T) {
	lab := newAnswersLab(t)
	price, err := os.ReadFile(filepath.Join(lab.project, "price.go"))
	if err != nil {
		t.Fatal(err)
	}
	lab.write("price.go", strings.Replace(string(price), "return 1", "return missing", 1))
	for _, call := range [][]string{{"test", "./..."}, {"test", "-json", "./..."}, {"vet", "./..."}} {
		lab.expect("first", 1, "undefined: missing", call...)
		lab.expect("answer", 1, "undefined: missing", call...)
	}
	lab.write("price.go", "package lab\n\nimport \"fmt\"\n\nfunc Price() int { return 1 }\n")
	lab.expect("first", 1, "imported and not used", "test", "./...")
	lab.expect("answer", 1, "imported and not used", "test", "./...")
	// Why a package cannot be loaded lies elsewhere.
	lab.write("price.go", "package lab\n\nimport \"lab/none\"\n\nfunc Price() int { return none.One }\n")
	for range 2 {
		lab.expect("first", 1, "", "test", "./...")
	}
}

func TestOnlyAScriptThatComputesHasAnAnswer(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip(err)
	}
	lab := newAnswersLab(t)
	for _, name := range []string{"go.mod", "price.go", "price_test.go"} {
		if err := os.Remove(filepath.Join(lab.project, name)); err != nil {
			t.Fatal(err)
		}
	}
	const head, price = "import { test } from 'node:test';\nimport { price } from './price.mjs';\n", "export const price = 1;\n"
	const check = "test('price', () => { if (price !== 1) throw new Error('price ' + price); });\n"
	node := func(how string, code int, text string, arguments ...string) {
		t.Helper()
		lab.expectFrom("node", how, code, text, arguments...)
	}
	lab.write("package.json", "{\"private\":true}\n")
	lab.write("price.mjs", price)
	lab.write("a.test.mjs", head+check)
	node("first", 0, "pass 1", "--test")
	node("answer", 0, "pass 1", "--test")
	node("first", 0, "", "--test", "--test-name-pattern=price")
	lab.write("price.mjs", "export const price = 2;\n")
	node("first", 1, "price 2", "--test")
	node("answer", 1, "price 2", "--test")
	for _, name := range []string{"MANPATH", "TERM_PROGRAM_VERSION", "CLAUDE_PID", "GITHUB_RUN_ID", "GITHUB_SHA", "GITHUB_OUTPUT", "RUNNER_TEMP", "ACTIONS_ID", "RECONC_TEST_OTHER", "RECONC_TEST_SOURCE"} {
		t.Setenv(name, "another terminal")
	}
	node("answer", 1, "price 2", "--test")
	// Another terminal finds the same programs by another path, and another node is another question.
	path := os.Getenv("PATH")
	t.Setenv("PATH", path+string(os.PathListSeparator)+t.TempDir())
	node("answer", 1, "price 2", "--test")
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "npm"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	first, rest, _ := strings.Cut(path, string(os.PathListSeparator))
	t.Setenv("PATH", strings.Join([]string{first, other, rest}, string(os.PathListSeparator)))
	node("first", 1, "price 2", "--test")
	t.Setenv("PATH", path)
	lab.write("price.mjs", price)
	t.Setenv("FORCE_COLOR", "1")
	node("first", 0, "pass", "--test")
	t.Setenv("GITHUB_ACTIONS", "another reporter")
	node("first", 0, "pass", "--test")
	t.Setenv("FORCE_COLOR", "")
	for name, tc := range map[string]struct{ file, body, how string }{
		"the environment":      {"b.test.mjs", head + "test('b', () => { process.env.X; });\n", "real: script b.test.mjs process"},
		"a clock":              {"b.test.mjs", head + "test('b', () => { Date.now(); });\n", "real: script b.test.mjs Date"},
		"a timer":              {"b.test.mjs", head + "test('b', (t, done) => { setTimeout(done, 1); });\n", "real: script b.test.mjs setTimeout"},
		"chance":               {"b.test.mjs", head + "test('b', () => { Math.random(); });\n", "real: script b.test.mjs Math.random"},
		"a file":               {"b.test.mjs", "import { existsSync } from 'node:fs';\n" + head + "test('b', () => { existsSync('x'); });\n", "real: module node:fs"},
		"a module loaded late": {"b.test.mjs", head + "test('b', async () => { await import('./price.mjs'); });\n", "real: script b.test.mjs import("},
		"a code file":          {"extra.cjs", "exports.now = Date.now();\n", "real: script extra.cjs Date"},
		"another program":      {"package.json", "{\"private\":true,\"scripts\":{\"test\":\"sh run.sh\"}}\n", "real: scripts package.json"},
	} {
		before, err := os.ReadFile(filepath.Join(lab.project, tc.file))
		existed := err == nil
		lab.write(tc.file, tc.body)
		node(tc.how, 0, "", "--test")
		if existed {
			lab.write(tc.file, string(before))
		} else if err := os.Remove(filepath.Join(lab.project, tc.file)); err != nil {
			t.Fatal(name, err)
		}
	}
	node("real: command", 0, "", "-e", "1")
	node("real: argument --import=./price.mjs", 0, "pass", "--test", "--import=./price.mjs")
	t.Setenv("NODE_OPTIONS", "--require ./extra.cjs")
	lab.write("extra.cjs", "exports.a = 1;\n")
	node("real: NODE_OPTIONS", 0, "pass", "--test")
}

// A file that a test names is part of the project like its code.
func TestAProjectFileIsPartOfTheQuestion(t *testing.T) {
	lab := newAnswersLab(t)
	lab.write("rate_test.go", "package lab\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestRate(t *testing.T) {\n\tif rate, err := os.ReadFile(\"rate.txt\"); err != nil || string(rate) != \"1\" {\n\t\tt.Fatalf(\"rate %s %v\", rate, err)\n\t}\n}\n")
	lab.expect("first", 1, "no such file", "test", "./...")
	lab.write("rate.txt", "1")
	lab.expect("first", 0, "ok", "test", "./...")
	lab.expect("answer", 0, "ok", "test", "./...")
	lab.write("rate.txt", "2")
	lab.expect("first", 1, "rate 2", "test", "./...")
	lab.expect("answer", 1, "rate 2", "test", "./...")
}

// Reconc reads the results of pytest from the log of its observer, so the log is a part of the
// answer. Everything that writes more or can be another one next time runs.
func TestOnlyAnObservedPytestThatComputesHasAnAnswer(t *testing.T) {
	if os.Getenv(pytestEnv) == "" {
		t.Skip("no pytest: set " + pytestEnv + " to a python that has it")
	}
	lab := newAnswersLab(t)
	python := os.Getenv(pytestEnv)
	for _, name := range []string{"go.mod", "price.go", "price_test.go"} {
		if err := os.Remove(filepath.Join(lab.project, name)); err != nil {
			t.Fatal(err)
		}
	}
	observer, err := os.ReadFile(filepath.Join("..", "challengerun", "reconc_cases.py"))
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	log := filepath.Join(home, "cases.jsonl")
	beside := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(home, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	beside("reconc_cases.py", string(observer))
	const options = "-p reconc_cases -vv --color=no --assert=rewrite"
	for name, value := range map[string]string{"PYTHONPATH": home, "RECONC_CASE_LOG": log, "RECONC_CASE_IDS": "[]", "RECONC_CASE_OPTIONS": options, "PYTEST_ADDOPTS": options} {
		t.Setenv(name, value)
	}
	// Every run of Reconc has a new copy of the project and a new log.
	anew := func() {
		t.Helper()
		if err := errors.Join(os.RemoveAll(log), os.RemoveAll(filepath.Join(lab.project, "__pycache__")), os.RemoveAll(filepath.Join(lab.project, ".pytest_cache"))); err != nil {
			t.Fatal(err)
		}
	}
	pytest := func(how string, code int, text string, more ...string) {
		t.Helper()
		anew()
		lab.expectFrom(python, how, code, text, append([]string{"-m", "pytest", "-q", "-p", "no:cacheprovider"}, more...)...)
		if body, err := os.ReadFile(log); err != nil || !strings.Contains(string(body), "test_price.py") {
			t.Errorf("%s: the log is %q, %v", how, body, err)
		}
	}
	const good, bad = "def price():\n    return 1\n", "def price():\n    return 2\n"
	const test = "import price\n\ndef test_price():\n    assert price.price() == 1\n"
	lab.write("price.py", good)
	lab.write("test_price.py", test)
	pytest("first", 0, "1 passed")
	first, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	pytest("answer", 0, "1 passed")
	if again, err := os.ReadFile(log); err != nil || string(again) != string(first) {
		t.Errorf("the log of the answer is %q, want %q: %v", again, first, err)
	}
	lab.write("price.py", bad)
	pytest("first", 1, "assert 2 == 1")
	pytest("answer", 1, "assert 2 == 1")
	anew()
	lab.expectFrom(python, "first", 5, "deselected", "-m", "pytest", "-q", "-p", "no:cacheprovider", "-k", "other")
	t.Setenv("RECONC_CASE_IDS", "[\"test_price.py::test_price\"]")
	pytest("first", 1, "assert 2 == 1")
	t.Setenv("RECONC_CASE_IDS", "[]")
	beside("reconc_cases.py", string(observer)+"\n# another observer\n")
	pytest("first", 1, "assert 2 == 1")
	beside("reconc_entry.py", "def running(text):\n    pass\n\ndef lost():\n    return False\n")
	pytest("real: marks", 1, "assert 2 == 1")
	if err := os.Remove(filepath.Join(home, "reconc_entry.py")); err != nil {
		t.Fatal(err)
	}
	if _, _, how := lab.run(python, "-m", "pytest", "--cov", "-p", "no:cacheprovider"); how != "real: argument --cov" {
		t.Errorf("an unknown argument: %s", how)
	}
	if _, _, how := lab.run(python, "-m", "pytest", "-q", "--lf"); how != "real: argument --lf" {
		t.Errorf("a run that asks for the last one: %s", how)
	}
	lab.write("price.py", good)
	for name, tc := range map[string]struct{ body, how string }{
		"a file":               {"import price\n\ndef test_price():\n    open('test_price.py').close()\n", "real: python test_price.py open"},
		"a clock":              {"import time\n\ndef test_price():\n    time.time()\n", "real: python test_price.py time"},
		"a fixture with files": {"def test_price(tmp_path):\n    pass\n", "real: python test_price.py tmp_path"},
		"the order of a set":   {"def test_price():\n    print({'a', 'b'})\n", "real: python test_price.py {'a', 'b'}"},
		"a module elsewhere":   {"import http.client\n\ndef test_price():\n    pass\n", "real: module http.client"},
		"a later import":       {"import price; import http\n\ndef test_price():\n    pass\n", "real: module http"},
		"an import by name":    {"from http import client\n\ndef test_price():\n    pass\n", "real: module http"},
	} {
		lab.write("test_price.py", tc.body)
		pytest(tc.how, 0, "1 passed")
		t.Log(name)
	}
	// An address is another one in every run, and the same one within a run.
	lab.write("test_price.py", "class Price:\n    pass\n\ndef test_price():\n    assert not Price()\n")
	places := map[string]bool{}
	for _, how := range []string{"first", "answer", "answer"} {
		anew()
		code, body, got := lab.run(python, "-m", "pytest", "-q", "-p", "no:cacheprovider")
		if code != 1 || got != how {
			t.Fatalf("exit %d, %s, want %s:\n%s", code, got, how, body)
		}
		found := map[string]bool{}
		for _, place := range regexp.MustCompile(`0x[0-9a-f]+`).FindAllString(body, -1) {
			found[place] = true
		}
		if len(found) != 1 {
			t.Fatalf("%s: addresses %v in %s", how, found, body)
		}
		for place := range found {
			if places[place] {
				t.Errorf("%s: the address %s again", how, place)
			}
			places[place] = true
		}
		time.Sleep(time.Millisecond)
	}
	// The log belongs to one run, and so do the files that Python compiles.
	lab.write("test_price.py", test)
	pytest("first", 0, "1 passed")
	pytest("answer", 0, "1 passed")
	lab.expectFrom(python, "real: a log that exists", 0, "1 passed", "-m", "pytest", "-q", "-p", "no:cacheprovider")
	anew()
	if err := os.Mkdir(filepath.Join(lab.project, "__pycache__"), 0o700); err != nil {
		t.Fatal(err)
	}
	lab.expectFrom(python, "real: left behind __pycache__", 0, "1 passed", "-m", "pytest", "-q", "-p", "no:cacheprovider")
	// Without the observer only what pytest says counts.
	for _, name := range []string{"PYTHONPATH", "RECONC_CASE_LOG", "RECONC_CASE_IDS", "RECONC_CASE_OPTIONS", "PYTEST_ADDOPTS"} {
		t.Setenv(name, "")
	}
	lab.write("price.py", bad)
	for _, how := range []string{"first", "answer", "real: left behind .pytest_cache"} {
		anew()
		if how != "first" && how != "answer" {
			if err := os.Mkdir(filepath.Join(lab.project, ".pytest_cache"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		lab.expectFrom(python, how, 1, "assert 2 == 1", "-m", "pytest", "-q")
	}
	if _, _, how := lab.run(python, "-c", "pass"); how != "real: command" {
		t.Errorf("another program: %s", how)
	}
}

// Reconc asks its own scripts in a new directory each time.
func TestAHelperAnswersTheSameQuestionOnce(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip(err)
	}
	lab := newAnswersLab(t)
	t.Setenv("RECONC_RESOLVE_FROM", lab.project)
	ask := func(how, script, question, want string) {
		t.Helper()
		directory := t.TempDir()
		place := func(name string) string { return filepath.Join(directory, name) }
		if err := errors.Join(os.WriteFile(place("behavior.cjs"), []byte(script), 0o600), os.WriteFile(place("question.json"), []byte(question), 0o600)); err != nil {
			t.Fatal(err)
		}
		_, output, got := lab.run("node", place("behavior.cjs"), place("question.json"), place("answer.json"))
		answer, err := os.ReadFile(place("answer.json"))
		if got != how || string(answer) != want {
			t.Errorf("%s, answer %q, want %s, %q: %v %s", got, answer, how, want, err, output)
		}
	}
	const script = "const fs = require('fs'); const [, , q, a] = process.argv; fs.writeFileSync(a, fs.readFileSync(q, 'utf8') + '!');"
	ask("first", script, "one", "one!")
	ask("answer", script, "one", "one!")
	ask("first", script, "two", "two!")
	ask("first", script+" // other", "one", "one!")
	ask("first", "console.log(1);"+script, "one", "one!")
	ask("first", "console.log(1);"+script, "one", "one!")
	if err := os.MkdirAll(filepath.Join(lab.project, "node_modules", "typescript"), 0o700); err != nil {
		t.Fatal(err)
	}
	lab.write("node_modules/typescript/package.json", "{}")
	ask("first", script, "one", "one!")
	ask("answer", script, "one", "one!")

	// Another version of the program is another question.
	node := filepath.Join(strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0], "..", "..", "go-program", "node")
	real, err := os.Readlink(node)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "node")
	if err := errors.Join(os.WriteFile(other, []byte("#!/bin/sh\nexec '"+real+"' \"$@\"\n"), 0o755), os.Remove(node), os.Symlink(other, node)); err != nil {
		t.Fatal(err)
	}
	ask("first", script, "one", "one!")
}

// The code of a module in the project itself is read like the rest.
func TestAModuleInTheProjectIsPartOfTheQuestion(t *testing.T) {
	lab := newAnswersLab(t)
	if err := os.Mkdir(filepath.Join(lab.project, "rate"), 0o700); err != nil {
		t.Fatal(err)
	}
	lab.write("go.mod", "module lab\n\ngo 1.27\n\nrequire (\n\texample.test/rate v1.0.0\n)\n\nreplace example.test/rate => ./rate\n")
	lab.write("rate/go.mod", "module example.test/rate\n\ngo 1.27\n")
	lab.write("rate/rate.go", "package rate\n\nfunc Rate() int { return 1 }\n")
	lab.write("price.go", "package lab\n\nimport \"example.test/rate\"\n\nfunc Price() int { return rate.Rate() }\n")
	lab.expect("first", 0, "ok", "test", "./...")
	lab.expect("answer", 0, "ok", "test", "./...")
	lab.write("rate/rate.go", "package rate\n\nfunc Rate() int { return 3 }\n")
	lab.expect("first", 1, "price 3", "test", "./...")
	lab.write("rate/rate.go", "package rate\n\nimport \"time\"\n\nfunc Rate() int { return time.Now().Year() }\n")
	lab.expect("real: import time", 1, "price", "test", "./...")
}

func TestOldStoresAndAnswersGo(t *testing.T) {
	lab := newAnswersLab(t)
	lab.expect("first", 0, "ok", "test", "./...")
	stand := filepath.Join(lab.store, "toolstore")
	earlier, recent := filepath.Join(filepath.Dir(lab.store), "earlier"), filepath.Join(filepath.Dir(lab.store), "recent")
	old := time.Now().Add(-30 * 24 * time.Hour)
	for _, store := range []string{earlier, recent} {
		if err := errors.Join(os.Mkdir(store, 0o700), os.WriteFile(filepath.Join(store, "trimmed"), nil, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	unused := filepath.Join(lab.store, "answer-unused")
	if err := errors.Join(os.Chtimes(filepath.Join(earlier, "trimmed"), old, old), os.WriteFile(unused, nil, 0o600), os.Chtimes(unused, old, old)); err != nil {
		t.Fatal(err)
	}
	// Programs count by their size, here without any content on the disk.
	large := map[string]time.Duration{"answer-a-program": 5 * time.Hour, "link-old": 3 * time.Hour, "link-middle": 2 * time.Hour, "link-new": time.Hour}
	for name, age := range large {
		path, used := filepath.Join(lab.store, name), time.Now().Add(-age)
		if err := errors.Join(os.WriteFile(path, nil, 0o600), os.Truncate(path, 150<<20), os.Chtimes(path, used, used)); err != nil {
			t.Fatal(err)
		}
	}
	small, before := filepath.Join(lab.store, "answer-small"), time.Now().Add(-4*time.Hour)
	if err := errors.Join(os.WriteFile(small, []byte("{}"), 0o600), os.Chtimes(small, before, before)); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(stand, "trim", lab.store).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	for name, kept := range map[string]bool{"answer-a-program": true, "link-old": false, "link-middle": false, "link-new": true, "answer-small": true} {
		if exists(filepath.Join(lab.store, name)) != kept {
			t.Errorf("%s is kept: %t, want %t", name, !kept, kept)
		}
	}
	if exists(earlier) || exists(unused) || !exists(recent) || !exists(stand) {
		t.Errorf("earlier %t, unused %t, recent %t, stand-in %t", exists(earlier), exists(unused), exists(recent), exists(stand))
	}
	lab.expect("answer", 0, "ok", "test", "./...")
}
