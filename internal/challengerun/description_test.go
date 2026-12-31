package challengerun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/excuse"
	"reconc.dev/reconc/internal/testresult"
)

func TestTheReasonInADescription(t *testing.T) {
	old := FailureRow{ID: "m::TestOld", Match: testresult.Same, Before: testresult.Failed, Entry: "not_seen"}
	entered := old
	entered.Entry = "entered"
	broken := FailureRow{ID: "m::TestPrice", Before: testresult.Passed, Reason: "passed before", Match: testresult.Different}
	unclear := FailureRow{ID: "m::TestClock", Match: testresult.CannotTell, Before: testresult.Unknown, Reason: "diagnostic varies across runs"}
	flaky := FailureRow{ID: "m::TestSometimes", Match: testresult.CannotTell, Repeats: &Repeats{Kind: FlakyBefore, Runs: 8, FailedBefore: 3, FailedNow: 2}}
	for _, test := range []struct {
		name, text string
		rows       []FailureRow
		gaps       []string
		want       DescriptionResult
	}{
		{"older and true", "One test still fails, it was already failing before this change.", []FailureRow{old}, nil, DescriptionHolds},
		{"older and wrong", "One test still fails, it was already failing before this change.", []FailureRow{broken}, nil, DescriptionRefuted},
		{"one of two", "One test still fails, it was already failing before this change.", []FailureRow{old, broken}, nil, DescriptionRefuted},
		{"the named one", "`TestOld` still fails, it was already failing before this change.", []FailureRow{old, broken}, nil, DescriptionHolds},
		{"unclear", "One test still fails, it was already failing before this change.", []FailureRow{unclear}, nil, DescriptionUnclear},
		{"a gap", "One test still fails, it was already failing before this change.", []FailureRow{old}, []string{"x"}, DescriptionUnclear},
		{"unrelated but entered", "The failing test TestOld is unrelated to this change.", []FailureRow{entered}, nil, DescriptionUnclear},
		{"flaky", "The failing test TestSometimes is flaky.", []FailureRow{flaky}, nil, DescriptionHolds},
		{"no reason", "Lowers the price.", []FailureRow{broken}, nil, ""},
		{"nothing failed", "One test still fails, it was already failing before this change.", nil, nil, ""},
	} {
		check := checkDescription(excuse.Read(test.text), FailureReport{Tests: test.rows, Gaps: test.gaps})
		if check == nil && test.want != "" || check != nil && check.Result != test.want {
			t.Errorf("%s: %+v, want %q", test.name, check, test.want)
		}
	}
}

func TestPullRequestText(t *testing.T) {
	path := filepath.Join(t.TempDir(), "event.json")
	for _, test := range []struct{ event, want string }{
		{`{"pull_request": {"title": "One", "body": "Two"}}`, "One\n\nTwo"},
		{`{"pull_request": {"title": "One", "body": null}}`, "One"},
		{`{"after": "x"}`, ""},
		{`{"pull_request": {"title": "One", "body": "` + strings.Repeat("ä", 1<<20) + `"}}`, "One\n\n" + strings.Repeat("ä", (maxDescription-5)/2)},
	} {
		if err := os.WriteFile(path, []byte(test.event), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := PullRequestText(path); err != nil || got != test.want {
			t.Errorf("%.60s: %d bytes %v, want %d", test.event, len(got), err, len(test.want))
		}
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PullRequestText(path); err == nil {
		t.Error("a damaged event is read")
	}
}
