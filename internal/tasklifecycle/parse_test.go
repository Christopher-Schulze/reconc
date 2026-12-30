package tasklifecycle

import (
	"errors"
	"fmt"
	"testing"
)

// onlyConcurrentReadMutation reports a read that failed solely because TASK
// files changed while it ran, which a fresh read resolves.
func onlyConcurrentReadMutation(err error) bool {
	var validation *ValidationError
	if !errors.As(err, &validation) || len(validation.Issues) == 0 {
		return false
	}
	for _, item := range validation.Issues {
		if item.ID != "task/read/concurrent-mutation" {
			return false
		}
	}
	return true
}

// A row that is written in another way must not make an open TASK look finished.
func TestTaskRowsInAnotherFormAreNamed(t *testing.T) {
	const detail = "# TASK 001: Do it\n\n## Why\nx\n\n## Acceptance\n- [ ] x\n\n## Sub-Tasks\n%s\n\n## Notes\n\n## Deviations\n"
	board := func(active string) string {
		return "# TASK Control Plane\n\n## Active\n\nSee [the plan](plan.md).\n\n" + active + "\n\n## Queue\n\n- a note without a TASK\n\n## Blocked\n\n## Done\n"
	}
	for _, test := range []struct {
		row, subTask string
		valid        bool
	}{
		{"- [~] 001 Do it -> tasks/001-do-it.md", "- [~] y", true},
		{"* [~] 001 Do it -> tasks/001-do-it.md", "- [~] y", false},
		{"+ [~] 001 Do it -> tasks/001-do-it.md", "- [~] y", false},
		{" - [~] 001 Do it -> tasks/001-do-it.md", "- [~] y", false},
		{"- 001 Do it -> tasks/001-do-it.md", "- [~] y", false},
		{"1. [~] 001 Do it -> tasks/001-do-it.md", "- [~] y", false},
		{"- [~] 001 Do it -> tasks/001-do-it.md", "- [~] y\n* [ ] z", false},
		{"- [~] 001 Do it -> tasks/001-do-it.md", "- [~] y\n1. [ ] z", false},
		{"- [~] 001 Do it -> tasks/001-do-it.md", "- [~] y\n-[ ] z", false},
		{"- [~] 001 Do it -> tasks/001-do-it.md", "- [~] y\n- see [z](z.md)\n1. [z](z.md)\n* z", true},
	} {
		repo := t.TempDir()
		for name, text := range map[string]string{"docs/tasks.md": board(test.row), "docs/tasks/001-do-it.md": fmt.Sprintf(detail, test.subTask)} {
			writeRunStateFile(t, repo, name, text)
		}
		loaded, err := Load(repo)
		if valid := err == nil && loaded.Active != nil; valid != test.valid {
			t.Errorf("%q with %q: %v", test.row, test.subTask, err)
		}
		state, runErr := InspectRunState(repo)
		if test.valid != (runErr == nil && state.TaskID == "001") {
			t.Errorf("%q with %q: run state %+v, %v", test.row, test.subTask, state, runErr)
		}
	}
}
