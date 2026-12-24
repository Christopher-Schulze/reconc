package agentsession

import (
	"path/filepath"
	"testing"
)

func TestRepeatedResultMovesToTheEnd(t *testing.T) {
	success := CommandResult{Command: "check", Outcome: "success", ToolUseID: "reconc-exec"}
	failure := CommandResult{Command: "check", Outcome: "failure", ToolUseID: "reconc-exec"}

	appended := emptyState(t.TempDir(), "one")
	for _, result := range []CommandResult{success, failure, success} {
		appended = AppendCommandResult(appended, result)
	}
	merged := emptyState(t.TempDir(), "one")
	merger := newEvidenceMerger(&merged)
	for _, results := range [][]CommandResult{{success, failure}, {success}} {
		if err := merger.merge(nil, nil, nil, nil, nil, results, nil); err != nil {
			t.Fatal(err)
		}
	}
	for name, state := range map[string]SessionState{"appended": appended, "merged across segments": merged} {
		if len(state.CommandResults) != 2 || state.CommandResults[1].Outcome != "success" {
			t.Errorf("%s: %#v", name, state.CommandResults)
		}
		if !normalizedCommandResults(state.CommandResults, state.CommandResultBytes) {
			t.Errorf("%s: retained size is wrong", name)
		}
	}
}

func TestLocateCommand(t *testing.T) {
	root := canonicalWriteTarget(t.TempDir())
	outside := canonicalWriteTarget(t.TempDir())
	for _, test := range []struct{ name, directory, command, want string }{
		{"unknown directory", "", "go test", "go test"},
		{"root", root, "cd app && go test", "cd app && go test"},
		{"subdirectory", filepath.Join(root, "app"), "go test", "cd app && go test"},
		{"space", filepath.Join(root, "my app"), "go test", "cd 'my app' && go test"},
		{"quote", filepath.Join(root, "it's"), "go test", `cd 'it'"'"'s' && go test`},
		{"sibling", filepath.Join(root, "app"), "cd ../web && go test", "cd web && go test"},
		{"back to the root", filepath.Join(root, "app"), "cd .. && go test", "go test"},
		{"chained", filepath.Join(root, "app"), "cd .. && cd web && go test", "cd web && go test"},
		{"dynamic target", filepath.Join(root, "app"), "cd $DIR && go test", "cd app && cd $DIR && go test"},
		{"outside", outside, "go test", "cd " + outside + " && go test"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := locateCommand(root, test.directory, test.command); got != test.want {
				t.Errorf("locateCommand = %q, want %q", got, test.want)
			}
		})
	}
}
