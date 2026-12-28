package testresult

import (
	"slices"
	"strings"
	"testing"
)

const panicStack = "\n\ngoroutine 7 [running]:\ntesting.tRunner.func1.2({0x1, 0x2})\n\t/go/src/testing/testing.go:2125 +0x1\npanic({0x1?, 0x2?})\n\t/go/src/runtime/panic.go:859 +0x1\n"

// Every text is what go test prints. None of them may lose a failure.
func TestDiscoveryKeepsEveryFailure(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		want         []string
		gaps         int
	}{
		{"parent fails after its subtests pass", "=== RUN   TestA\n=== RUN   TestA/b\n    a_test.go:3: broke\n--- FAIL: TestA (0.00s)\n    --- PASS: TestA/b (0.00s)\nFAIL\nFAIL\tp\t0.1s\n", []string{"p::TestA"}, 0},
		{"no final newline", "=== RUN   TestA\nglued--- FAIL: TestA (0.00s)\nFAIL\nFAIL\tp\t0.1s\n", []string{"p::TestA"}, 0},
		{"skip beside a failure", "=== RUN   TestA\n--- SKIP: TestA (0.00s)\n=== RUN   TestB\n--- FAIL: TestB (0.00s)\nFAIL\nFAIL\tp\t0.1s\n", []string{"p::TestB"}, 0},
		{"printed line looks like a crash", "=== RUN   TestA\npanic: only printed\n--- FAIL: TestA (0.00s)\nFAIL\nexit status 1\nFAIL\tp\t0.1s\n", []string{"p::TestA"}, 0},
		{"build failed", "# p\n./a.go:3: bad\nFAIL\tp [build failed]\nFAIL\n", nil, 1},
	} {
		got := GoText(tc.output)
		if !slices.Equal(got.Failures(), tc.want) || len(got.Gaps) != tc.gaps {
			t.Errorf("%s: %v, gaps %v", tc.name, got.Failures(), got.Gaps)
		}
	}
	if got := GoText("--- FAIL: TestA (0.00s)\nFAIL\tp [build failed]\n"); !slices.Contains(got.Gaps, "p: build failed") {
		t.Errorf("unnamed build failure: %v", got.Gaps)
	}
}

func goLog(lines ...string) string {
	var out strings.Builder
	for _, line := range lines {
		out.WriteString(line + "\n")
	}
	return out.String()
}

func goCrash(before, panicText, frame string) Case {
	quote := func(s string) string { return strings.NewReplacer("\n", `\n`, "\t", `\t`, `"`, `\"`).Replace(s) }
	lines := []string{`{"Action":"run","Package":"m.test/p","Test":"TestP"}`}
	if before != "" {
		lines = append(lines, `{"Action":"output","Package":"m.test/p","Test":"TestP","Output":"`+before+`\n","OutputType":"error"}`)
	}
	lines = append(lines,
		`{"Action":"output","Package":"m.test/p","Test":"TestP","Output":"--- FAIL: TestP (0.00s)\n","OutputType":"frame"}`,
		`{"Action":"output","Package":"m.test/p","Test":"TestP","Output":"`+quote(panicText+"\n")+`"}`,
		`{"Action":"output","Package":"m.test/p","Test":"TestP","Output":"`+quote(strings.TrimPrefix(panicStack, "\n")+frame+"m.test/p_test.TestP(0x1)\n\t/tree/a_test.go:4 +0x2\ntesting.tRunner(0x1, 0x2)\n\t/go/src/testing/testing.go:2195 +0x1\n")+`"}`,
		`{"Action":"fail","Package":"m.test/p","Test":"TestP"}`, `{"Action":"fail","Package":"m.test/p"}`)
	return Go(goLog(lines...), false).Cases["m.test/p::TestP"]
}

func TestCrashDiagnosticIsComplete(t *testing.T) {
	const text = "panic: assignment to entry in nil map [recovered, repanicked]"
	a := goCrash("", text, "m.test/p.A(...)\n\t/tree/shop.go:2 +0x1\n")
	b := goCrash("", text, "m.test/p.B(...)\n\t/tree/shop.go:3 +0x1\n")
	if a.State != Crashed || Compare([4]Case{a, a, a, a}) != Same || Compare([4]Case{a, a, b, b}) != Different {
		t.Errorf("another function of the project: %q %q", a.Diagnostic, b.Diagnostic)
	}
	// A failing call in the standard library belongs to its project caller.
	std := goCrash("", text, "encoding/json.Marshal(...)\n\t/go/src/encoding/json/encode.go:9 +0x1\nm.test/p.B(...)\n\t/tree/shop.go:3 +0x1\n")
	if std.Diagnostic != b.Diagnostic {
		t.Errorf("standard library frame: %q", std.Diagnostic)
	}
	one, two := goCrash("a_test.go:3: got 1", text, ""), goCrash("a_test.go:3: got 2", text, "")
	if one.State != Crashed || Compare([4]Case{one, one, two, two}) != Different {
		t.Errorf("failure before the crash is lost: %q", one.Diagnostic)
	}
	signal := func(counter string) Case {
		return goCrash("", "panic: runtime error: nil pointer\n[signal SIGSEGV: segmentation violation code=0x2 addr=0x0 pc="+counter+"]", "")
	}
	old, now := signal("0x100222fb4"), signal("0x10077afb4")
	if Compare([4]Case{old, old, now, now}) != Same || !strings.Contains(old.Diagnostic, "addr=0x0]") {
		t.Errorf("program counter of the binary: %q", old.Diagnostic)
	}
}

func TestEventsBesideOtherPrograms(t *testing.T) {
	const fail = `{"Action":"output","Package":"p","Test":"TestA","Output":"a_test.go:3: old\n","OutputType":"error"}` + "\n" +
		`{"Action":"fail","Package":"p","Test":"TestA"}` + "\n" + `{"Action":"fail","Package":"p"}` + "\n"
	for _, before := range []string{"go test ./...\n", "# p\n{}\n", "{\n\t\"p\": {}\n}\n"} {
		if got := Go(before+fail+"make: *** [test] Error 1\n", false); len(got.Gaps) != 0 || len(got.Failures()) != 1 {
			t.Errorf("%q: %v", before, got.Gaps)
		}
	}
	if got := Go(`{"Time":"2026","Action":"out`+"\n"+fail, false); len(got.Gaps) == 0 {
		t.Error("a broken event is no gap")
	}
	race := strings.Replace(fail, "a_test.go:3: old", "testing.go:1712: race detected during execution of test", 1)
	item := Go(race, false).Cases["p::TestA"]
	if item.State != Failed || Compare([4]Case{item, item, item, item}) != CannotTell {
		t.Errorf("the race itself is unknown: %+v", item)
	}
	parent := `{"Action":"run","Package":"p","Test":"TestA"}` + "\n" + `{"Action":"run","Package":"p","Test":"TestA/b"}` + "\n" +
		`{"Action":"pass","Package":"p","Test":"TestA/b"}` + "\n"
	if got := Go(parent+`{"Action":"fail","Package":"p","Test":"TestA"}`+"\n"+`{"Action":"fail","Package":"p"}`+"\n", false); !slices.Equal(got.Failures(), []string{"p::TestA"}) {
		t.Errorf("silent parent: %+v", got)
	}
	if got := Go(parent+`{"Action":"pass","Package":"p","Test":"TestA"}`+"\n"+`{"Action":"pass","Package":"p"}`+"\n", false); got.Cases["p::TestA"].State != Passed {
		t.Errorf("a passed parent is known: %+v", got)
	}
}

func TestHeadlines(t *testing.T) {
	for _, tc := range [][4]string{
		{"a.py:7\nE   assert 85 == 95\na.py:7: x", "a.py:7\nE   assert 85 == 95\na.py:7: x", "assert 85 == 95", "assert 85 == 95"},
		{"a.py:7\nE   assert 1", "a.py:7\nE   assert 2", "E   assert 1", "E   assert 2"},
		{"", "a_test.go:3: old", "", "a_test.go:3: old"},
		{"", "Expected values to be equal:\n\n90 !== 100", "", "Expected values to be equal: 90 !== 100"},
	} {
		if old, now := Headlines(tc[0], tc[1]); old != tc[2] || now != tc[3] {
			t.Errorf("%q: %q %q", tc, old, now)
		}
	}
}

// A package that does not compile is named, and the others keep their results.
func TestGoNamesThePackageThatDoesNotBuild(t *testing.T) {
	const output = `{"ImportPath":"m.test/shop","Action":"build-output","Output":"./shop.go:3:26: cannot use\\n"}
{"ImportPath":"m.test/shop","Action":"build-fail"}
{"Action":"start","Package":"m.test/shop"}
{"Action":"output","Package":"m.test/shop","Output":"FAIL\\tm.test/shop [build failed]\\n"}
{"Action":"fail","Package":"m.test/shop","Elapsed":0,"FailedBuild":"m.test/shop"}
{"Action":"run","Package":"m.test/other","Test":"TestA"}
{"Action":"pass","Package":"m.test/other","Test":"TestA"}
{"Action":"pass","Package":"m.test/other"}
`
	report := Go(output, false)
	if len(report.Gaps) != 1 || report.Gaps[0] != "m.test/shop: build failed" || report.Cases["m.test/other::TestA"].State != Passed {
		t.Fatalf("%+v", report)
	}
	first, _, _ := strings.Cut(output, "\n{\"Action\":\"start\"")
	if report = Go(first+"\n", false); len(report.Gaps) != 1 || report.Gaps[0] != "build failed" {
		t.Fatalf("%+v", report)
	}
}
