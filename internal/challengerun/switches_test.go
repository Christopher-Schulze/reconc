//go:build !windows

package challengerun

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/challenge"
)

const switchedSource = `package v

import (
	"bytes"
	"errors"
	"strings"
)

type Kind[T any] struct{ value T }

func Render(name string, upper bool) (string, error) {
	var out bytes.Buffer
	n, err := out.WriteString(name)
	if err != nil {
		return "", err
	}
	text := out.String()
	if upper {
		text = strings.ToUpper(text)
	}
	if n == 0 {
		return "", errors.New("empty")
	}
	parts := strings.Split(text, "-")
	for _, part := range parts {
		if part == "" {
			continue
		}
		out.Reset()
	}
	name = name + "!"
	return text + sign(n), nil
}

func sign(n int) string {
	switch {
	case n > 3:
		return "+"
	default:
		return "-"
	}
}

func never() int {
	x := 1
	return x
}

func Wrap[T any](value T) (kind Kind[T]) {
	kind.value = value
	return kind
}

func shadow(text string) string {
	if text := text + "?"; text != "" {
		text := text + "."
		return text
	}
	return text
}
`

const switchedTest = `package v

import "testing"

func TestRender(t *testing.T) {
	if got, err := Render("a-b", true); got != "A-B-" || err != nil {
		t.Fatal(got, err)
	}
	if _, err := Render("", false); err == nil {
		t.Fatal("accepted")
	}
	_ = Wrap(3)
	if shadow("a") != "a?." {
		t.Fatal(shadow("a"))
	}
}
`

func switchedProject(t *testing.T) *project {
	t.Helper()
	p := newProject(t, "go test ./...", files{"go.mod": goModule, "old.go": "package v\n\nfunc Old() int { return 1 }\n"})
	p.write(files{"new.go": switchedSource, "new_test.go": switchedTest})
	p.prove()
	return p
}

// An added file does not build without itself, so only switches can answer.
func TestSwitchesAnswerForAddedCode(t *testing.T) {
	t.Parallel()
	p := switchedProject(t)
	short := p.challenge(Options{})
	p.expect(short, challenge.PartlyUnnoticed, "")
	state := func(report Report, kind challenge.PartKind, start int) challenge.PartState {
		for _, part := range report.Detail.Parts {
			if part.Kind == kind && part.Start == start {
				return part.State
			}
		}
		return "missing"
	}
	line := func(text string) int {
		index := strings.Index(switchedSource, text)
		if index < 0 {
			t.Fatalf("no %q", text)
		}
		return strings.Count(switchedSource[:index], "\n") + 1
	}
	for _, name := range []string{"func Render", "func sign", "func never", "func Wrap", "func shadow"} {
		want := challenge.Noticed
		if name == "func never" || name == "func Wrap" {
			want = challenge.PartUnnoticed
		}
		if got := state(short, challenge.PartFunction, line(name)); got != want {
			t.Errorf("%s: %s", name, got)
		}
	}
	if slices.ContainsFunc(short.Detail.Parts, func(part challenge.Part) bool { return part.Kind == challenge.PartStatement }) {
		t.Error("statements without --detail")
	}
	full := p.challenge(Options{Detail: true})
	if full.Result != short.Result {
		t.Errorf("detail changed the answer: %s", full.Result)
	}
	for text, want := range map[string]challenge.PartState{
		"n, err := out": challenge.Noticed, "if err != nil {": challenge.PartUnnoticed, "return \"\", err\n": challenge.PartUnnoticed,
		"text := out": challenge.Noticed, "if upper": challenge.Noticed, "if n == 0": challenge.Noticed, "parts := ": challenge.PartUnnoticed,
		"continue": challenge.PartUnnoticed, "out.Reset()": challenge.PartUnnoticed, "name = name": challenge.PartUnnoticed,
		"return text + sign": challenge.Noticed, "return \"+\"": challenge.PartUnnoticed, "return \"-\"": challenge.Noticed, "x := 1": challenge.PartUnnoticed,
	} {
		if got := state(full, challenge.PartStatement, line(text)); got != want {
			t.Errorf("%q: %s, want %s", text, got, want)
		}
	}
	// text := text + "." uses the name it hides, so it stays with its function.
	if got := state(full, challenge.PartStatement, line("text := text + \".\"")); got != "missing" {
		t.Errorf("hidden name: %s", got)
	}
	total := 0
	for _, part := range full.Detail.Parts {
		total += part.Lines
	}
	if total != full.Detail.CodeLines || full.Detail.CheckedLines*10 < full.Detail.CodeLines*7 {
		t.Errorf("lines %d of %d, checked %d", total, full.Detail.CodeLines, full.Detail.CheckedLines)
	}
}

// A switched-off call must not run: clearing its result would keep its effect.
func TestSwitchedOffStatementHasNoEffect(t *testing.T) {
	t.Parallel()
	p := newProject(t, "go test ./...", files{"go.mod": goModule, "old.go": "package v\n"})
	p.write(files{"new.go": "package v\n\nimport \"bytes\"\n\nfunc Fill(out *bytes.Buffer) {\n\t_, err := out.WriteString(\"1234567\")\n\tif err != nil {\n\t\tpanic(err)\n\t}\n}\n",
		"new_test.go": "package v\n\nimport (\n\t\"bytes\"\n\t\"testing\"\n)\n\nfunc TestFill(t *testing.T) {\n\tvar out bytes.Buffer\n\tFill(&out)\n\tif out.Len() != 7 {\n\t\tt.Fatal(out.Len())\n\t}\n}\n"})
	p.prove()
	report := p.challenge(Options{Detail: true})
	for _, part := range report.Detail.Parts {
		if part.Start == 6 && part.State == challenge.Noticed {
			return
		}
	}
	t.Fatalf("%+v", report.Detail)
}

// The same answer as a function whose body somebody empties by hand.
func TestSwitchesAgreeWithEditsByHand(t *testing.T) {
	t.Parallel()
	p := switchedProject(t)
	report := p.challenge(Options{Detail: true})
	lines := strings.SplitAfter(switchedSource, "\n")
	compared := 0
	for _, part := range report.Detail.Parts {
		if part.Kind != challenge.PartStatement || part.State != challenge.Noticed && part.State != challenge.PartUnnoticed {
			continue
		}
		text := strings.Join(lines[part.Start-1:part.End], "")
		trimmed := strings.TrimSpace(text)
		if strings.Contains(strings.SplitN(trimmed, "\n", 2)[0], ":=") && !strings.HasPrefix(trimmed, "if ") && !strings.HasPrefix(trimmed, "for ") || strings.HasPrefix(trimmed, "return") {
			// Without its declaration or its return the text does not build.
			continue
		}
		edited := strings.Join(slices.Concat(lines[:part.Start-1], []string{"if false {\n", text, "}\n"}, lines[part.End:]), "")
		p.write(files{"new.go": edited})
		failed := p.sh("go test ./... >/dev/null 2>&1; echo $?") != "0"
		if failed != (part.State == challenge.Noticed) {
			t.Errorf("%s: by hand failed=%v, switched %s", fmt.Sprint(part.Start, "-", part.End), failed, part.State)
		}
		compared++
	}
	if compared < 6 {
		t.Fatalf("only %d comparisons", compared)
	}
}

// Endless recursion is stopped early. A program that really goes deep is not
// asked by a switch, so its own depth never looks like a failing test. There the
// functions are emptied one by one.
func TestSwitchesAndDeepRecursion(t *testing.T) {
	const source = "package v\n\nfunc Depth(n int) int {\n\tvar room [1024]byte\n\tif n == 0 {\n\t\treturn int(room[0])\n\t}\n\treturn 1 + Depth(n-1)\n}\n\nfunc Forgotten() int { return 1 }\n"
	for name, tc := range map[string]struct {
		depth string
		state challenge.PartState
	}{"ends without its condition": {"10", challenge.Noticed}, "deeper than the limit": {"200_000", "not asked"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "go test ./...", files{"go.mod": goModule, "old.go": "package v\n"})
			p.write(files{"new.go": source, "new_test.go": goTest("Depth", "\tif Depth("+tc.depth+") != "+tc.depth+" {\n\t\tt.Fatal()\n\t}")})
			p.prove()
			report := p.challenge(Options{Detail: true})
			got := challenge.PartState("not asked")
			for _, part := range report.Detail.Parts {
				if part.Kind == challenge.PartStatement && part.Start == 5 {
					got = part.State
				}
				if want := map[string]challenge.PartState{"Depth": challenge.Noticed, "Forgotten": challenge.PartUnnoticed}[part.Function]; part.Kind == challenge.PartFunction && part.State != want {
					t.Errorf("%+v", part)
				}
			}
			if got != tc.state {
				t.Errorf("%s, want %s: %+v", got, tc.state, report.Detail)
			}
		})
	}
}
