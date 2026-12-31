package shellcommand

import "testing"

func TestCallsKnowWhatSurroundsThem(t *testing.T) {
	for _, test := range []struct {
		command         string
		alone, enclosed bool
	}{
		{"go test ./...", true, false},
		{"cd web && npm test", true, false},
		{". .venv/bin/activate && pytest", true, false},
		{"{ go test ./...; }", true, false},
		{"x=1; S=/tmp/a; go test ./...", true, false},
		{"set -o pipefail; go test ./... | tail -5", false, false},
		{"set -euo pipefail && go test ./... 2>&1 | tail -5 | cat", false, false},
		{"unknown; set -o pipefail; go test ./... | sh swap.sh", false, true},
		{"go test ./... > out.txt 2>&1", true, false},
		{"go vet ./... && go test ./... && go build ./...", false, false},
		{"rm -rf dist && go test ./... && rm -rf dist", false, true},
		{"unknown && go test ./... && unknown", false, true},
		{"unknown && go test ./... && git -c user.name=c --no-pager log", false, false},
		{"unknown && go test ./... && git restore .", false, true},
		{"unknown && go test ./... && timeout 5 env A=1 npx prettier --check .", false, false},
		{"unknown && go test ./... && npx tsx swap.ts", false, true},
		{"unknown && go test ./... && uv run ruff check", false, false},
		{"unknown && go test ./... && uv run swap.py", false, true},
		{"unknown && go test ./... && python3 -m mypy .", false, false},
		{"unknown && go test ./... && go run ./swap", false, true},
		{"unknown && go test ./... && $TOOL", false, true},
		{"unknown && go test ./... && go $VERB", false, true},
		{"unknown && go test ./... && echo done >> log.txt", false, true},
		{"unknown && go test ./... && echo done >&2", false, false},
		{"unknown && go test ./... && echo done >& log.txt", false, true},
		{"unknown && { go test ./...; } > log.txt", false, true},
		{"unknown && go test ./... && (cd web && npm run lint)", false, false},
		{"unknown && go test ./... && (cd web && mv a b)", false, true},
		{"unknown && go test ./... && exit 0", false, true},
	} {
		found := false
		for _, call := range SuccessfulCalls(test.command) {
			if call.Words[0] != "go" || call.Words[1] != "test" {
				if call.Words[0] != "npm" && call.Words[0] != "pytest" {
					continue
				}
				if len(call.Words) > 1 && call.Words[1] != "test" {
					continue
				}
			}
			found = true
			if call.Alone != test.alone || call.Enclosed != test.enclosed {
				t.Errorf("%s: alone=%t enclosed=%t, want %t and %t", test.command, call.Alone, call.Enclosed, test.alone, test.enclosed)
			}
		}
		if !found {
			t.Errorf("%s: the tests are missing", test.command)
		}
	}
}
