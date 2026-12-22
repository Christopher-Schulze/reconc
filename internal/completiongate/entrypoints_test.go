package completiongate

import (
	"bytes"
	"encoding/hex"
	"errors"

	"reconc.dev/reconc/internal/schema"
)

// VerifyReport validates the self-digest of an already rendered completion
// result. Candidate freshness still requires a new Evaluate call.
func VerifyReport(report *Report) error {
	if report == nil {
		return errors.New("completion report is nil")
	}
	if !schema.AcceptsFormat(schema.CompletionReport, report.Schema, report.FormatVersion) {
		return errors.New("unsupported completion report schema or format version")
	}
	expected, err := reportDigest(report)
	if err != nil {
		return err
	}
	if expected == "" || !equalDigest(report.Digest, expected) {
		return errors.New("completion report digest mismatch")
	}
	return nil
}

func equalDigest(left, right string) bool {
	leftBytes, leftErr := hex.DecodeString(left)
	rightBytes, rightErr := hex.DecodeString(right)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftBytes, rightBytes)
}
