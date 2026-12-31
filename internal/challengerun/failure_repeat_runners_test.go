package challengerun

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The same flaky test in other runners: it fails in every second run on both states. Vitest and
// Jest take the way of the other script runners and start too slowly for so many runs.
func TestAFlakyTestInOtherRunners(t *testing.T) {
	const script = `
%s
import { readFileSync, appendFileSync, existsSync } from 'node:fs';
import { state } from './state.mjs';
test('sometimes', () => {
  const count = '%s/' + state();
  const runs = existsSync(count) ? readFileSync(count, 'utf8').length : 0;
  appendFileSync(count, '.');
  if (runs %% 2 === 0) throw new Error('lost');
});
test('other', () => {});
`
	const python = `import os
from state import state

def test_sometimes():
    count = '%s/' + state()
    runs = os.path.getsize(count) if os.path.exists(count) else 0
    with open(count, 'a') as f:
        f.write('.')
    if runs %% 2 == 0:
        raise AssertionError('lost')
`
	pytest := os.Getenv("RECONC_TEST_PYTEST")
	for _, runner := range []struct{ name, command, program, needs, head string }{
		{"pytest", "", "", pytest, ""},
		{"bun", "bun test", "bun", "none", "import { test } from 'bun:test';"},
		{"node", "node --test", "node", "none", "import { test } from 'node:test';"},
	} {
		t.Run(runner.name, func(t *testing.T) {
			if runner.needs == "" {
				t.Skip("the runner is not set; see scripts/tests")
			}
			if _, err := exec.LookPath(runner.program); runner.program != "" && err != nil {
				t.Skip(err)
			}
			directory, source, old, now := t.TempDir(), "state.mjs", "export function state() { return 'old'; }\n", "export function state() { return 'now'; }\n"
			project := files{"some.test.mjs": fmt.Sprintf(script, runner.head, directory), "package.json": "{\"private\":true}\n", ".gitignore": "node_modules\n__pycache__\n"}
			command := runner.command
			if command == "" {
				command, source = pytest+" -m pytest -q", "state.py"
				old, now = "def state():\n    return 'old'\n", "def state():\n    return 'now'\n"
				project = files{"test_some.py": fmt.Sprintf(python, directory), ".gitignore": "__pycache__\n"}
			}
			project[source] = old
			p := newProject(t, command, project)
			p.write(files{source: now})
			report, err := Failures(t.Context(), FailureOptions{Repo: p.root, Base: "HEAD", Command: command, Flaky: true})
			if err != nil || len(report.Tests) != 1 || report.Tests[0].Repeats == nil {
				t.Fatalf("%+v %v", report, err)
			}
			row := report.Tests[0]
			if row.Repeats.Kind != FlakyBefore || !strings.Contains(row.Reason, "failed in 4 of 8 runs before and in 4 of 8 now") {
				t.Errorf("%+v: %s\n%s\n%s", row.Repeats, row.Reason, row.PreviousMessage, row.Message)
			}
		})
	}
}
