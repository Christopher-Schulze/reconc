//go:build !windows

package challengerun

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/testresult"
)

// programKinds is one package for each way in which a test program can end.
var programKinds = map[string]string{
	"passes":     `func TestX(t *testing.T) { t.Log("fine") }`,
	"fails":      `func TestX(t *testing.T) { t.Errorf("first\nsecond"); t.Fatal("third") }`,
	"unfinished": `func TestX(t *testing.T) { fmt.Print("no end of line"); t.Fail() }`,
	"skips":      `func TestX(t *testing.T) { t.Skip("not here") }`,
	"below":      `func TestX(t *testing.T) { t.Run("a b", func(t *testing.T) { t.Error("lost") }); t.Run("c", func(t *testing.T) {}) }`,
	"together":   "func TestX(t *testing.T) { t.Parallel(); t.Error(\"x\") }\n\nfunc TestY(t *testing.T) { t.Parallel(); t.Error(\"y\") }",
	"panics":     `func TestX(t *testing.T) { var m map[string]int; m["a"] = 1 }`,
	"exits":      `func TestX(t *testing.T) { os.Exit(3) }`,
	"ends":       `func TestX(t *testing.T) { os.Exit(0) }`,
	"killed":     `func TestX(t *testing.T) { p, _ := os.FindProcess(os.Getpid()); _ = p.Kill(); select {} }`,
	"main":       "func TestMain(m *testing.M) { m.Run(); fmt.Println(\"left open\"); os.Exit(4) }\n\nfunc TestX(t *testing.T) {}",
	"silent":     "func TestMain(m *testing.M) { os.Exit(0) }\n\nfunc TestX(t *testing.T) {}",
	"marks":      `func TestX(t *testing.T) { fmt.Println("--- FAIL: TestX (0.00s)\nFAIL\n{\"Action\":\"fail\"}"); fmt.Fprintln(os.Stderr, "beside") }`,
	// What a test can see of its start is the same as well.
	"sees": `func TestX(t *testing.T) {
	directory, _ := os.Getwd()
	arguments := strings.Join(os.Args[1:], " ")
	below, _ := filepath.Rel(os.TempDir(), os.Args[0])
	t.Errorf("%s|%s|%s|%s|%s", directory, os.Getenv("PWD"), arguments, strings.Trim(below, "0123456789"), os.Getenv("GOFLAGS"))
	environment := os.Environ()
	slices.Sort(environment)
	for _, entry := range environment {
		if !strings.HasPrefix(entry, "TMPDIR=") && !strings.HasPrefix(entry, "GOFLAGS=") {
			t.Error(entry)
		}
	}
}`,
	// Nothing of one run is left in the next one.
	"writes": `func TestX(t *testing.T) {
	for _, name := range []string{"left", filepath.Join(os.TempDir(), "left")} {
		if _, err := os.Stat(name); err == nil {
			t.Error("seen before")
		}
		if err := os.WriteFile(name, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}`,
}

var (
	spentTime   = lazyregexp.New(`\d+\.\d+s\b`)
	programPlac = lazyregexp.New(`go-build\d+|0x[0-9a-f]+|goroutine \d+`)
)

// A program that is started again gives the same report as another go test.
func TestAStartedProgramAnswersLikeGoTest(t *testing.T) {
	const command = "go test ./..."
	project := files{"go.mod": "module m.test\n\ngo 1.27\n", "empty/empty.go": "package empty\n"}
	var ids []string
	for name, body := range programKinds {
		project[name+"/some_test.go"] = "package some\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"path/filepath\"\n\t\"slices\"\n\t\"strings\"\n\t\"testing\"\n)\n\nvar _ = []any{fmt.Sprint, os.Exit, filepath.Join, slices.Sort[[]string], strings.Trim}\n\n" + body + "\n"
		ids = append(ids, "m.test/"+name+"::TestX")
		if name == "together" {
			ids = append(ids, "m.test/"+name+"::TestY")
		}
	}
	slices.Sort(ids)
	p := newProject(t, command, project)
	c := newComparison(t, p, command)
	programs := startedPrograms{}
	var reports []testresult.Report
	for run, plan := range []runPlan{{ids: ids}, {ids: ids, programs: programs}, {ids: ids, programs: programs}, {ids: ids, programs: programs}} {
		seen, err := c.run(t.Context(), plan)
		if err != nil {
			t.Fatal(err)
		}
		if noted := programs[strings.Join(ids, "\x00")]; (noted != nil) != (run > 0) {
			t.Fatalf("run %d: noted programs %+v", run, noted)
		}
		for id, item := range seen.report.Cases {
			for _, text := range []*string{&item.Diagnostic, &item.Log, &item.Around} {
				*text = programPlac.ReplaceAllString(spentTime.ReplaceAllString(*text, "TIME"), "PLACE")
			}
			seen.report.Cases[id] = item
		}
		slices.Sort(seen.report.Gaps)
		reports = append(reports, seen.report)
	}
	if len(reports[0].Cases) < len(programKinds)-1 || len(reports[0].Gaps) == 0 {
		t.Fatalf("the kinds are missing: %+v", reports[0])
	}
	for run, report := range reports[1:] {
		if reflect.DeepEqual(report, reports[0]) {
			continue
		}
		t.Errorf("run %d: gaps %q, want %q", run+1, report.Gaps, reports[0].Gaps)
		for id, want := range reports[0].Cases {
			if got := report.Cases[id]; got != want {
				t.Errorf("run %d: %s:\n%+v\nwant\n%+v", run+1, id, got, want)
			}
		}
	}
}

// newComparison is a comparison of the present state before its first run.
func newComparison(t *testing.T, p *project, command string) *comparison {
	t.Helper()
	private, err := openCopy(t.Context(), p.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := private.close(); err != nil {
			t.Error(err)
		}
	})
	report := &FailureReport{Command: command, Base: p.sh("git rev-parse HEAD")}
	return &comparison{checkout: p.root, below: ".", private: private, links: openLinks(private.home), report: report}
}

// A flaky test is built once on each state. A command that can do more than one go test runs
// completely every time.
func TestRepeatsStartTheProgramAgain(t *testing.T) {
	program, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		command string
		calls   int
	}{
		{"go test ./...", 2},
		{"true && go test ./...", 2 * flakyRuns},
	} {
		t.Run(test.command, func(t *testing.T) {
			directory := t.TempDir()
			for _, state := range []string{"before", "now"} {
				if err := os.WriteFile(filepath.Join(directory, "TestSometimes0-"+state), []byte("FP"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// Every call of go test leaves a line.
			calls := filepath.Join(directory, "calls")
			tools := filepath.Join(directory, "tools")
			if err := os.Mkdir(tools, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(tools, "go"), fmt.Appendf(nil, "#!/bin/sh\n[ \"$1\" != test ] || echo >>'%s'\nexec '%s' \"$@\"\n", calls, program), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))
			p := newProject(t, test.command, flakyTests(directory, []string{`t.Fatal("lost")`}))
			p.write(files{"state.go": "package shop\n\nfunc State() string { return \"now\" }\n"})
			report, err := Failures(t.Context(), FailureOptions{Repo: p.root, Base: "HEAD", Command: test.command, Flaky: true})
			if err != nil || len(report.Tests) != 1 || report.Tests[0].Repeats == nil || report.Tests[0].Repeats.Kind != FlakyBefore || report.Tests[0].Repeats.FailedNow != 4 {
				t.Fatalf("%+v %v", report, err)
			}
			body, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			// The runs of the two whole states and of the marked one come on top.
			repeats := strings.Count(string(body), "\n") - (report.Runs - 2*flakyRuns)
			if repeats != test.calls {
				t.Errorf("%d calls of go test in the repeats, want %d", repeats, test.calls)
			}
		})
	}
}

// Only a single go test can be started again without the command around it.
func TestWhatIsOneGoTest(t *testing.T) {
	for _, test := range []struct {
		command, flags string
		want           bool
	}{
		{"go test ./...", "", true},
		{" go test -v -race -run 'A|B' -timeout 30s ./a ./b ", "", true},
		{"go test ./...", "-mod=mod -count=1", true},
		{"go test ./... | cat", "", false},
		{"go test ./... > out", "", false},
		{"go test ./a; go test ./b", "", false},
		{"go test ./a || go test ./b", "", false},
		{"go generate ./... && go test ./...", "", false},
		{"cd a && go test ./...", "", false},
		{"A=1 go test ./...", "", false},
		{"go test $PACKAGES", "", false},
		{"(go test ./...)", "", false},
		{"make test", "", false},
		{"go vet ./...", "", false},
		{"go test -cover ./...", "", false},
		{"go test -coverprofile=c.out ./...", "", false},
		{"go test -exec wrapper ./...", "", false},
		{"go test -bench . ./...", "", false},
		{"go test -p 1 ./...", "", false},
		{"go test -fuzz F .", "", false},
		{"go test ./... -args -x", "", false},
		{"go test ./...", "-exec=wrapper", false},
		{"go test ./...", "-cover", false},
		{"go test ./...", "-p=1", false},
	} {
		if got := oneGoTest(test.command, []string{"A=b", "GOFLAGS=" + test.flags}); got != test.want {
			t.Errorf("%q with GOFLAGS %q: %t", test.command, test.flags, got)
		}
	}
}

// A process that a test leaves behind can hold the output. Go waits for it and calls that a
// failure of the package, so a program that is started again does the same.
func TestAProgramWhoseOutputStaysOpenFails(t *testing.T) {
	temporary := t.TempDir()
	if err := os.WriteFile(filepath.Join(temporary, "some.test"), []byte("#!/bin/sh\nsleep 30 &\necho PASS\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	call := programCall{pkg: "m.test", place: "some.test", directory: temporary, environment: os.Environ(), temporary: "/none", limit: time.Minute, wait: 2 * time.Second}
	run, err := call.start(t.Context(), temporary)
	if err != nil || !run.held || run.timedOut {
		t.Fatalf("%+v %v", run, err)
	}
	if text := call.ending(run); !strings.HasPrefix(text, "PASS\n*** Test I/O incomplete 2s after exiting.\n") || !strings.Contains(text, "\x16FAIL\tm.test\t") {
		t.Errorf("%q", text)
	}
}
