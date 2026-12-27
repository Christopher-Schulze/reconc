package testresult

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCrashScope(t *testing.T) {
	for _, tc := range []struct {
		name, header, stack, leaf string
		paused, passed, truncated bool
		want                      State
	}{
		{"parent", "panic: bad", "p.TestRoot()\n\tp_test.go:5\ntesting.tRunner()", "TestRoot", false, false, false, Crashed},
		{"several", "fatal error: stack overflow", "p.TestRoot.func1()\n\tp_test.go:4\ntesting.tRunner()", "TestRoot/b", false, false, false, Unknown},
		{"paused", "fatal error: stack overflow", "p.TestRoot.func1()\n\tp_test.go:4\ntesting.tRunner()", "TestRoot/b", true, false, false, Crashed},
		{"detached", "panic: late", "p.TestRoot.func1.1()\n\tp_test.go:8\ncreated by p.TestRoot.func1 in goroutine 3", "TestRoot/b", false, false, false, Unknown},
		{"late", "panic: late", "p.TestLate.func1()\n\tp_test.go:9\ncreated by p.TestLate in goroutine 3", "TestLate", false, true, false, Crashed},
		{"shared", "panic: late", "p.helper()\n\thelp.go:3\ncreated by p.helper in goroutine 3\n\ngoroutine 4 [running]:\np.TestLate()", "TestLate", false, true, false, Passed},
		{"timeout", "panic: test timed out after 1s\n\trunning tests:\n\t\tTestRoot/b (1s)", "", "TestRoot/b", false, false, false, TimedOut},
		{"timeout several", "panic: test timed out after 1s\n\trunning tests:\n\t\tTestRoot/b (1s)\n\t\tTestOther (1s)", "", "TestRoot/b", false, false, false, Unknown},
		{"truncated", "panic: bad", "p.TestRoot.func1()\n\tp_test.go:2\ntesting.tRunner()", "TestRoot/b", true, false, true, Unknown},
		{"exit", "", "", "TestOther", false, false, false, Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var data strings.Builder
			encoder := json.NewEncoder(&data)
			emit := func(action, name, output string) {
				if err := encoder.Encode(goEvent{Action: action, Package: "p", Test: name, Output: output}); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range []string{"TestRoot", "TestRoot/a", "TestRoot/b", "TestOther"} {
				emit("run", name, "")
			}
			if tc.paused {
				emit("pause", "TestRoot/a", "")
			}
			if tc.passed {
				emit("run", "TestLate", "")
				emit("pass", "TestLate", "")
			}
			if tc.header != "" {
				emit("output", "", tc.header+"\n\ngoroutine 3 [running]:\n"+tc.stack+"\n")
			}
			emit("fail", "", "")
			got := Go(data.String(), tc.truncated)
			if got.Cases["p::"+tc.leaf].State != tc.want || got.Cases["p::TestOther"].State != Unknown {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestIncompleteDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		cut        bool
	}{
		{"old toolchain", "", false}, {"orphan", "error-continue", false}, {"truncated", "error", true},
	} {
		data := `{"Action":"output","Package":"p","Test":"TestA","Output":"t.Fatal in a log","OutputType":"` + tc.kind + `"}
{"Action":"fail","Package":"p","Test":"TestA"}
{"Action":"fail","Package":"p"}
`
		item := Go(data, tc.cut).Cases["p::TestA"]
		if item.State != Failed || Compare([4]Case{item, item, item, item}) != CannotTell {
			t.Errorf("%s: %+v", tc.name, item)
		}
	}
}

func TestPytestPhases(t *testing.T) {
	const id = "a.py::TestX::test_it[a - b]"
	const start = `{"phase":"collect","ids":["a.py::TestX::test_it[a - b]","a.py::TestX::test_it[c]"]}
`
	for _, tc := range []struct {
		setup, call, teardown string
		want                  State
	}{
		{"passed", "failed", "passed", Failed}, {"failed", "", "passed", Unknown}, {"passed", "failed", "failed", Unknown}, {"skipped", "", "passed", Skipped},
	} {
		var log strings.Builder
		log.WriteString(start)
		for _, phase := range []struct{ name, outcome string }{{"setup", tc.setup}, {"call", tc.call}, {"teardown", tc.teardown}} {
			if phase.outcome != "" {
				log.WriteString(`{"phase":"` + phase.name + `","id":"` + id + `","outcome":"` + phase.outcome + `"}` + "\n")
			}
		}
		log.WriteString(`{"phase":"end","status":1}`)
		got := Pytest(log.String(), 1)
		if got.Cases[id].State != tc.want || got.Cases["a.py::TestX::test_it[c]"].State != NotRun {
			t.Errorf("%+v", got)
		}
	}
}
