package testresult

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// Four independent executions of the same suite, two per revision. Only
// runner framing, timestamps and the private roots were removed.
func TestRunnerDiagnostics(t *testing.T) {
	for _, suite := range []struct {
		prefix string
		count  int
	}{{"go", 37}, {"py", 15}} {
		var reports [4]Report
		for i := range reports {
			data, err := os.ReadFile(fmt.Sprintf("testdata/%s%d.jsonl", suite.prefix, i+1))
			if err != nil {
				t.Fatal(err)
			}
			if suite.prefix == "go" {
				reports[i] = Go(string(data), false)
			} else {
				reports[i] = Pytest(string(data), 1)
			}
			if len(reports[i].Gaps) > 0 || len(reports[i].Failures()) != suite.count || !slices.Equal(reports[i].Failures(), reports[0].Failures()) {
				t.Fatalf("%s run %d: %v, %v", suite.prefix, i, reports[i].Gaps, reports[i].Failures())
			}
		}
		for _, name := range reports[0].Failures() {
			var cases [4]Case
			for i := range cases {
				cases[i] = reports[i].Cases[name]
			}
			// Historical labels include some varying values that the strict rule
			// cannot safely discard. A varying path, port or pointer stays unknown.
			want := CannotTell
			switch {
			case strings.Contains(name, "Same_FixedService"), strings.Contains(name, "Same_MultiLine"), strings.Contains(name, "Same_leaf"), strings.Contains(name, "Same_ChangingLog"), strings.Contains(name, "test_same_after_print"), strings.Contains(name, "test_same_in_class"), strings.Contains(name, "test_same_refused"), strings.Contains(name, "test_same_tmp_path"):
				want = Same
			case strings.Contains(name, "Different_Temp"), strings.Contains(name, "Different_HTTPPath"), strings.Contains(name, "Different_BesidePointer"):
				want = CannotTell
			case strings.Contains(strings.ToLower(name), "different"):
				want = Different
			}
			if got := Compare(cases); got != want {
				t.Errorf("%s: %s, expected %s", name, got, want)
			}
		}
	}
}

func TestDiagnosticPairs(t *testing.T) {
	body, err := os.ReadFile("testdata/comparisons.json")
	if err != nil {
		t.Fatal(err)
	}
	var pairs [][5]string
	if err := json.Unmarshal(body, &pairs); err != nil || len(pairs) != 41 {
		t.Fatalf("%d: %v", len(pairs), err)
	}
	for _, pair := range pairs {
		var cases [4]Case
		for i := range cases {
			cases[i] = Case{ID: "pkg::Test", State: Failed, Diagnostic: pair[i+1]}
		}
		want := CannotTell
		if pair[1] != "" && pair[1] == pair[2] && pair[3] != "" && pair[3] == pair[4] {
			want = Different
			if pair[1] == pair[3] {
				want = Same
			}
		}
		if got := Compare(cases); got != want || got == Same && pair[0] != "same" {
			t.Errorf("%q: %s, want %s", pair, got, want)
		}
	}
}
