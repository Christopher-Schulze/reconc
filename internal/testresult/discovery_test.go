package testresult

import (
	"slices"
	"strings"
	"testing"
)

func TestDiscovery(t *testing.T) {
	const failure = "--- FAIL: TestTable (0.00s)\n    --- FAIL: TestTable/b (0.00s)\n"
	for _, tc := range []struct {
		name, output string
		want         []string
		incomplete   bool
	}{
		{"same name", failure + "FAIL\tp\t0.1s\n" + failure + "FAIL\tq\t0.3s\n", []string{"p::TestTable/b", "q::TestTable/b"}, false},
		{"TestMain", "exit status 1\nFAIL\tp\t0.1s\n", nil, true},
		{"abrupt exit", "=== RUN   TestA\nexit status 1\nFAIL\tp\t0.1s\n", nil, true},
		{"panic", "--- PASS: TestA (0.01s)\n=== RUN   TestB\npanic: bad\n\ngoroutine 3 [running]:\np.TestB()\n\tshop_test.go:8\ntesting.tRunner()\nFAIL\tp\t0.3s\n", []string{"p::TestB"}, false},
		{"unassigned", "=== RUN   TestA\npanic: bad\n\ngoroutine 3 [running]:\np.helper()\nFAIL\tp\t0.2s\n", nil, true},
		{"truncated", failure, nil, true},
	} {
		got := GoText(tc.output)
		if !slices.Equal(got.Failures(), tc.want) || (len(got.Gaps) > 0) != tc.incomplete {
			t.Errorf("%s: %+v", tc.name, got)
		}
	}
}

func TestParameterIdentities(t *testing.T) {
	prefix := "path/test_py.py::TestShop::test_price[" + strings.Repeat("x", 300)
	input := "FAILED " + prefix + "a - b] - AssertionError: 1\nFAILED " + prefix + "c] - AssertionError: 2\n"
	got := Names(TextFailures(input))
	if !slices.Equal(got, []string{prefix + "a - b]", prefix + "c]"}) {
		t.Fatalf("%q", got)
	}
	if got := Display("A\x1b\x00\u202eB\r\nC"); got != "AB" {
		t.Fatalf("unsafe display %q", got)
	}
}

func TestPytestMixed(t *testing.T) {
	const data = "{\"phase\":\"collect\",\"ids\":[\"test_a.py::test_f[1]\",\"test_a.py::test_f[2]\"]}\n"
	log := data
	for _, id := range []string{"1", "2"} {
		for _, phase := range []string{"setup", "call", "teardown"} {
			outcome := "passed"
			if phase == "call" && id == "2" {
				outcome = "failed"
			}
			log += "{\"phase\":\"" + phase + "\",\"id\":\"test_a.py::test_f[" + id + "]\",\"outcome\":\"" + outcome + "\"}\n"
		}
	}
	if got := Pytest(log+"{\"phase\":\"end\",\"status\":1}", 1); len(got.Gaps) != 0 || !slices.Equal(got.Failures(), []string{"test_a.py::test_f[2]"}) {
		t.Fatalf("%+v", got)
	}
	if got := Pytest("{\"phase\":\"collection_error\"}\n{\"phase\":\"end\",\"status\":2}", 2); len(got.Gaps) == 0 || len(got.Failures()) != 0 {
		t.Fatalf("%+v", got)
	}
}
