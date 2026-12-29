package testresult

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoProcess(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       map[string]State
	}{
		{"subtests", `t.Run("first",func(t *testing.T){ t.Log("noise"); t.Errorf("wrong 95, want 90\n   detail") }); t.Run("second",func(t *testing.T){ panic("oh") })`, map[string]State{"TestSuite/first": Failed, "TestSuite/second": Crashed}},
		{"parent", `t.Run("first",func(t *testing.T){ t.Error("wrong") }); panic("oh")`, map[string]State{"TestSuite/first": Failed, "TestSuite": Crashed}},
		{"skip", `t.Run("first",func(t *testing.T){t.SkipNow()}); t.Run("second",func(t *testing.T){t.Fail()})`, map[string]State{"TestSuite/first": Skipped, "TestSuite/second": Failed}},
		{"parallel", `t.Run("first",func(t *testing.T){t.Parallel(); t.Log("noise")}); t.Run("second",func(t *testing.T){t.Parallel(); panic("broken")})`, map[string]State{"TestSuite/second": Crashed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, body := range map[string]string{"go.mod": "module example.test/results\n\ngo 1.27\n", "suite_test.go": "package suite\nimport \"testing\"\nfunc TestSuite(t *testing.T){" + tc.body + "}\n"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.CommandContext(t.Context(), "go", "test", "-json", "-count=1", "./...")
			cmd.Dir = dir
			output, err := cmd.CombinedOutput()
			if err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 {
				t.Fatalf("%v %s", err, output)
			}
			got := Go(string(output), false)
			for name, want := range tc.want {
				item, ok := got.Cases["example.test/results::"+name]
				if !ok || item.State != want {
					t.Fatalf("%s expected %s, got %+v\n%s", name, want, got, output)
				}
				if tc.name == "subtests" && name == "TestSuite/first" && (!strings.Contains(item.Diagnostic, "wrong 95, want 90\n           detail") || strings.Contains(item.Diagnostic, "noise")) {
					t.Errorf("%q", item.Diagnostic)
				}
			}
		})
	}
}

func TestComparison(t *testing.T) {
	for _, tc := range []struct {
		old, now, again string
		want            Match
	}{
		{"a  b", "a b", "a b", Different}, {"95", "85", "85", Different},
		{"localhost:99", "localhost:98", "localhost:97", CannotTell}, {"", "", "", CannotTell},
		{"a", "a", "a", Same},
	} {
		test := func(message string) Case { return Case{ID: "p::Test", State: Failed, Diagnostic: message} }
		if got := Compare([4]Case{test(tc.old), test(tc.old), test(tc.now), test(tc.again)}); got != tc.want {
			t.Errorf("%+v: %s", tc, got)
		}
	}
}

func TestPanicComparison(t *testing.T) {
	run := func(detail, line string) Case {
		pkg := goPackage{tests: map[string]*goCase{"TestShop": {active: true}}}
		pkg.trace.WriteString("panic: bad\n" + detail + "\n\ngoroutine 3 [running]:\np.check()\n\tshop.go:" + line + " +0xa\np.TestShop()\n\tshop_test.go:2 +0x1\n")
		pkg.crash("p", &Report{})
		item := pkg.tests["TestShop"]
		return Case{ID: "p::TestShop", State: item.state, Diagnostic: item.message.String()}
	}
	old := run("price 1", "3")
	if old.State != Crashed || old.Diagnostic != "panic: bad\nprice 1\n\tshop.go:3\n\tshop_test.go:2" {
		t.Fatal(old)
	}
	for _, current := range []Case{run("price 2", "3"), run("price 1", "4")} {
		if got := Compare([4]Case{old, old, current, current}); got != Different {
			t.Errorf("%+v: %s", current, got)
		}
	}
}
