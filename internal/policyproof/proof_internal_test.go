package policyproof

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/runtime"
)

func TestValidateRecordRejectsStoredNonBlockingDecision(t *testing.T) {
	repo := t.TempDir()
	report := runtime.NewEmptyReport(repo, filepath.Join(repo, ".reconc", "policy.lock.json"), policy.ModeBlock, runtime.Empty())
	report.Finalize()
	record, err := newRecord(repo, "check", strings.Repeat("a", 64), &report)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateRecord(record, repo); err == nil || !strings.Contains(err.Error(), "not an unresolved block") {
		t.Fatalf("stored non-blocking receipt was accepted: %v", err)
	}
}

// The kept receipt is what the next caller gets, so nobody may change it.
func TestLoadLatestKeepsItsRecordApart(t *testing.T) {
	t.Setenv("RECONC_CLAUDE_STATE_DIR", t.TempDir())
	repo := t.TempDir()
	report := policyProofBlockingReport(repo)
	fill := func(value reflect.Value) {
		for index := range value.NumField() {
			if field := value.Field(index); field.Type() == reflect.TypeFor[[]string]() && field.CanSet() && value.Type().Field(index).Tag.Get("json") != "-" {
				field.Set(reflect.ValueOf([]string{"original"}))
			}
		}
	}
	fill(reflect.ValueOf(&report.Violations[0]).Elem())
	fill(reflect.ValueOf(&report.Inputs).Elem())
	report.Inputs.WriteEpochs = map[string]uint64{"original": 1}
	report.Inputs.CommandResults = []runtime.CommandResult{{Command: "original", Outcome: "success"}}
	if err := Store(repo, "check", strings.Repeat("a", 64), report); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		record, found, err := LoadLatest(repo)
		if err != nil || !found {
			t.Fatal(found, err)
		}
		body, err := json.Marshal(record)
		if err != nil || strings.Contains(string(body), "changed") {
			t.Fatalf("%v %s", err, body)
		}
		if err := validateRecord(record, repo); err != nil {
			t.Fatal(err)
		}
		change := func(value reflect.Value) {
			for index := range value.NumField() {
				if field := value.Field(index); field.Type() == reflect.TypeFor[[]string]() && field.CanInterface() && field.Len() > 0 {
					field.Index(0).SetString("changed")
				}
			}
		}
		change(reflect.ValueOf(record.Report).Elem())
		change(reflect.ValueOf(&record.Report.Violations[0]).Elem())
		change(reflect.ValueOf(&record.Report.Inputs).Elem())
		record.Report.Inputs.WriteEpochs["original"] = 2
		record.Report.Inputs.WriteEpochs["changed"] = 1
		record.Report.Inputs.CommandResults[0].Command = "changed"
	}
}
