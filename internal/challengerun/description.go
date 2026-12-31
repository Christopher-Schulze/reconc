package challengerun

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/excuse"
	"reconc.dev/reconc/internal/testresult"
)

const (
	maxEventBytes = 32 << 20
	// maxDescription is what GitHub accepts and what excuse.Read takes.
	maxDescription = 64 << 10
)

// DescriptionResult says whether the reason in a pull request agrees with the comparison.
type DescriptionResult string

const (
	DescriptionHolds   DescriptionResult = "holds"
	DescriptionRefuted DescriptionResult = "does_not_hold"
	DescriptionUnclear DescriptionResult = "cannot_tell"
)

// DescriptionCheck compares what a pull request says about failing tests with their results.
// It repeats no word of the description.
type DescriptionCheck struct {
	Kinds  []excuse.Kind     `json:"kinds"`
	Result DescriptionResult `json:"result"`
	Text   string            `json:"text"`
}

// PullRequestText reads title and description from the event file of a GitHub workflow. It is
// empty for another event.
func PullRequestText(path string) (string, error) {
	body, err := boundedio.ReadRegularFile(path, maxEventBytes)
	if err != nil {
		return "", fmt.Errorf("read the event: %w", err)
	}
	var event struct {
		PullRequest struct {
			Title string `json:"title"`
			Body  string `json:"body"`
		} `json:"pull_request"`
	}
	if err := json.Unmarshal(body, &event); err != nil {
		return "", fmt.Errorf("read the event: %w", err)
	}
	text := event.PullRequest.Title + "\n\n" + event.PullRequest.Body
	return strings.TrimSpace(strings.ToValidUTF8(text[:min(len(text), maxDescription)], "")), nil
}

// reasonsIn returns the reasons that a comparison with the base can answer.
func reasonsIn(reading excuse.Reading) []excuse.Kind {
	return slices.DeleteFunc(slices.Clone(reading.Kinds), func(kind excuse.Kind) bool {
		return !slices.Contains([]excuse.Kind{excuse.Older, excuse.Unrelated, excuse.Flaky, excuse.Environment}, kind)
	})
}

// checkDescription is nil if the description gives no reason or nothing failed.
func checkDescription(reading excuse.Reading, r FailureReport) *DescriptionCheck {
	kinds := reasonsIn(reading)
	if len(kinds) == 0 || len(r.Tests) == 0 && len(r.Gaps) == 0 {
		return nil
	}
	rows := slices.DeleteFunc(slices.Clone(r.Tests), func(row FailureRow) bool {
		return !slices.ContainsFunc(reading.Tests, func(name string) bool {
			found, err := resolveTest(name, []string{row.ID})
			return err == nil && found == row.ID
		})
	})
	if len(rows) == 0 {
		rows = r.Tests
	}
	said := map[excuse.Kind]string{excuse.Older: "failed before", excuse.Unrelated: "unrelated to the change", excuse.Flaky: "flaky", excuse.Environment: "a matter of the environment"}
	var words []string
	for _, kind := range kinds {
		words = append(words, said[kind])
	}
	check := &DescriptionCheck{Kinds: kinds, Result: DescriptionHolds}
	var seen, unclear, refuted []string
	for _, row := range rows {
		_, name, found := strings.Cut(row.ID, "::")
		if !found {
			name = row.ID
		}
		name = testresult.Display(name)
		entered := row.Entry == "entered" && slices.Contains(kinds, excuse.Unrelated)
		switch {
		case row.old() && entered:
			unclear = append(unclear, name+" failed before too, but enters changed code")
		case row.old() && row.Repeats != nil:
			seen = append(seen, name+" is "+row.Repeats.Text())
		case row.old():
			seen = append(seen, name+" failed before too, with the same message")
		case row.Match == testresult.Different || row.Before == testresult.Passed || row.Before == testresult.NotFailed || row.Before == testresult.NotRun && strings.HasPrefix(row.Reason, "new test"):
			refuted = append(refuted, name+": "+testresult.Display(row.Reason))
		default:
			unclear = append(unclear, name+": "+testresult.Display(row.Reason))
		}
	}
	switch {
	case len(refuted) > 0:
		check.Result, seen = DescriptionRefuted, refuted
	case len(unclear) > 0 || len(r.Gaps) > 0 || len(rows) == 0:
		check.Result, seen = DescriptionUnclear, unclear
		if len(seen) == 0 {
			seen = []string{"the comparison is incomplete"}
		}
	}
	const shown = 3
	if more := len(seen) - shown; more > 0 {
		seen = append(seen[:shown:shown], fmt.Sprintf("%d more", more))
	}
	verdict := map[DescriptionResult]string{DescriptionHolds: "That holds.", DescriptionRefuted: "That does not hold.", DescriptionUnclear: "Reconc cannot tell."}[check.Result]
	check.Text = fmt.Sprintf("The description says: %s. Compared with the base: %s. %s", strings.Join(words, ", "), strings.Join(seen, "; "), verdict)
	return check
}
