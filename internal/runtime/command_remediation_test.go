package runtime

import "testing"

func TestCommandAdviceIsReadyToPaste(t *testing.T) {
	for _, test := range []struct {
		name     string
		commands []string
		staged   bool
		want     string
	}{
		{"one", []string{"go test ./..."}, false, "Run: reconc exec . --shell -- 'go test ./...'"},
		{"no quotes needed", []string{"make"}, false, "Run: reconc exec . --shell -- make"},
		{"alternatives", []string{"make", "go test"}, false, "Run one of: reconc exec . --shell -- make; reconc exec . --shell -- 'go test'"},
		{"special characters", []string{"echo '$x'", "a;b"}, false, `Run one of: reconc exec . --shell -- 'echo '"'"'$x'"'"''; reconc exec . --shell -- 'a;b'`},
		{"staged", []string{"make"}, true, "Run: reconc exec . --staged --shell -- make (index-bound: a session result does not prove staged content)"},
	} {
		if got := commandRecommendedAction(test.commands, ".", test.staged); got != test.want {
			t.Errorf("%s: %s, want %s", test.name, got, test.want)
		}
	}
	if got := missingCommandsAction([]string{"make", "ls"}, false); got != "Run each of: reconc exec . --shell -- make; reconc exec . --shell -- ls" {
		t.Error(got)
	}
}
