package policyproof_test

import (
	"fmt"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/policyproof"
	reconcruntime "reconc.dev/reconc/internal/runtime"
)

func TestAMassChangeKeepsItsUnresolvedBlock(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	report := blockingReport(repo)
	paths := make([]string, 20_000)
	for index := range paths {
		paths[index] = fmt.Sprintf("services/customer-accounts/internal/handlers/module%d/handler_%d.go", index%60, index)
	}
	report.Inputs.WritePaths = paths
	template := report.Violations[0]
	report.Violations = nil
	for index := range 20 {
		violation := template
		violation.RuleID, violation.MatchedPaths = fmt.Sprintf("rule-%02d", index), paths
		report.Violations = append(report.Violations, violation)
	}
	report.Finalize()
	if err := policyproof.Store(repo, "check", strings.Repeat("a", 64), report); err != nil {
		t.Fatalf("a block of %d rules over %d files has no receipt: %v", len(report.Violations), len(paths), err)
	}
	record, found, err := policyproof.LoadLatest(repo)
	if err != nil || !found {
		t.Fatalf("LoadLatest: found=%v err=%v", found, err)
	}
	if record.Report.Decision != reconcruntime.DecisionBlock || len(record.Report.Violations) != 20 || record.Report.Violations[19].RuleID != "rule-19" {
		t.Fatalf("the receipt lost a rule: %+v", record.Report.RuleIDs)
	}
	if len(record.Report.Violations[0].MatchedPaths) == 0 || len(report.Violations[0].MatchedPaths) != len(paths) || len(report.Inputs.WritePaths) != len(paths) {
		t.Fatal("the receipt has no example path or the caller's report was shortened")
	}
}
