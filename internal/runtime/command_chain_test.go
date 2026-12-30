package runtime

import (
	"testing"

	"reconc.dev/reconc/internal/policy"
)

// The success of a chain joined by && is the success of each of its calls.
func TestASuccessfulChainProvesEachOfItsCalls(t *testing.T) {
	const repo = "/workspace/project"
	for _, test := range []struct {
		command, expected string
		want              bool
	}{
		{"npm ci && npm run build && npm test", "npm test", true},
		{"npm test -- --ci && npm run build", "npm test", true},
		{"CI=1 npm test", "npm test", true},
		{"CI=true npm test > out.log 2>&1", "npm test", true},
		{"(cd web && npm ci && npm test)", "cd web && npm test", true},
		{"source .venv/bin/activate && pytest -q", "pytest", true},
		{".venv/bin/python -m pytest -q", "python -m pytest", true},
		{"cd web && npm test", "npm test", false},
		{"npm run build && npm test -- one.test.ts", "npm test", false},
		// The shell reports the result of the last command in a sequence.
		{"npm run build; npm test", "npm test", true},
		{"set -euo pipefail\nnpm run lint\nnpm test > out.log 2>&1", "npm test", true},
		{"export CI=1\nnpm test", "npm test", true},
		{"npm run lint; npm ci && npm test", "npm test", true},
		{"npm test; npm run lint", "npm test", false},
		{"npm test; echo done", "npm test", false},
		{"cd web; npm test", "npm test", false},
		{"cd web; npm test", "cd web && npm test", false},
		{"set -e; cd web; npm test", "cd web && npm test", true},
		{"set -euo pipefail\ncd web\nnpm ci\nnpm test", "cd web && npm test", true},
		{"set -o errexit; cd web; npm test", "cd web && npm test", true},
		{"set -e; set +e; cd web; npm test", "cd web && npm test", false},
		{"set -o pipefail; cd web; npm test", "cd web && npm test", false},
		{"set -e; cd web && npm ci; npm test", "cd web && npm test", false},
		{"set -e; cd web; npm test", "npm test", false},
		{"export NODE_OPTIONS=--test-only; npm test", "npm test", false},
		{"PATH=/tmp; npm test", "npm test", false},
		{"set -n; npm test", "npm test", false},
		{"set -o noexec; npm test", "npm test", false},
		{"alias npm=true; npm test", "npm test", false},
		{"npm() { true; }; npm test", "npm test", false},
		{"exit 0; npm test", "npm test", false},
		{"npm run watch & npm test", "npm test", false},
		{"npm run build || true; npm test", "npm test", false},
		{"python swap.py; npm test && python swap.py", "npm test", false},
		// A comment is no part of a command.
		{"# all tests\nnpm test", "npm test", true},
		{"npm test # all of them", "npm test", true},
		{"npm run build && npm test # && nothing else", "npm test", true},
		{"echo '# not a comment' && npm test", "npm test", true},
		{"npm test -- '#one'", "npm test", false},
		{"# npm test\nnpm run build", "npm test", false},
		{"npm run build # npm test", "npm test", false},
		// These start the tests and report their result.
		{"time npm test", "npm test", true},
		{"timeout -k 5 300 npm test", "npm test", true},
		{"nice -n 10 npm test && npm run lint", "npm test", true},
		{"command npm test", "npm test", true},
		{"env CI=1 npm test", "npm test", true},
		{"env NODE_ENV=x PATH=/tmp npm test", "npm test", false},
		{"env -i npm test", "npm test", false},
		{"sudo npm test", "npm test", false},
		{"exec npm test", "npm test", false},
		{"timeout 300 npm test | tail", "npm test", false},
		{"npm run build || npm test", "npm test", false},
		{"npm run build && npm test || true", "npm test", false},
		{"npm run build && npm test | tail", "npm test", false},
		{"npm run build && ! npm test", "npm test", false},
		{"npm run build && npm test &", "npm test", false},
		{"trap 'exit 0' EXIT && npm test", "npm test", false},
		{"command cd web && npm test", "npm test", false},
		{`trap "exit ${ZERO:-0}" EXIT && npm test`, "npm test", false},
		{"hash -p /usr/bin/true npm && npm test", "npm test", false},
		{"printf -v PATH %s /tmp/bin && npm test", "npm test", false},
		{`printf -v "$NAME" %s /tmp/bin && npm test`, "npm test", false},
		{`printf "$OPTION" %s /tmp/bin && npm test`, "npm test", false},
		{"read PATH < file && npm test", "npm test", false},
		{"enable -f lib npm && npm test", "npm test", false},
		{"zmodload zsh/files && npm test", "npm test", false},
		{"printf 'start' && npm test", "npm test", true},
		{`echo "$HOME" && npm test`, "npm test", true},
		{"source ./env.sh && pytest", "pytest", false},
		{"PATH=/tmp npm test", "npm test", false},
		{"echo 'a && npm test'", "npm test", false},
		// The steps before the tests, or those after them, leave the files alone.
		{"git stash && npm test", "npm test", true},
		{"npm test && git stash pop", "npm test", true},
		{"./gen.sh && npm test && git add -A && git commit -m \"$(cat <<'EOF'\nwork\nEOF\n)\"", "npm test", true},
		{"npx tsc --noEmit && npm test && npx eslint .", "npm test", true},
		{"docker compose up -d && npm test && docker compose down", "npm test", true},
		{"npm run build > /tmp/build.log 2>&1 && npm test && rm out.txt", "npm test", true},
		{"./gen.sh > /tmp/gen.log && npm test && npm run lint 2>&1 | tail -5", "npm test", true},
		{"./gen.sh && npm test && npm run lint | tee a.js", "npm test", false},
		// Otherwise nobody observed the content that passed.
		{"git stash && npm test && git stash pop", "npm test", false},
		{"git -C . stash -q && npm run lint && npm test && git stash pop -q", "npm test", false},
		{"(git stash) && npm test && (git stash pop)", "npm test", false},
		{"cp a.js /tmp/x && git checkout -q a.js && npm test && cp /tmp/x a.js", "npm test", false},
		{"cat old.js > a.js && npm test && cat new.js > a.js", "npm test", false},
		{"git stash && npm test && echo $(git stash pop)", "npm test", false},
		{"git stash | cat && npm test && git stash pop | cat", "npm test", false},
		{"git stash && npm test && trap 'git stash pop' EXIT", "npm test", false},
		{"python swap.py && npm test && python swap.py", "npm test", false},
		{"go generate ./... && npm test && cp bad.js a.js", "npm test", false},
		{"git -c core.hooksPath=h commit -m x && npm test && git -c core.hooksPath=h commit -m y", "npm test", false},
	} {
		results := []CommandResult{{Command: test.command, Outcome: CommandOutcomeSuccess}}
		if got := len(matchingCommandResults(results, []string{test.expected}, CommandOutcomeSuccess, repo)) == 1; got != test.want {
			t.Errorf("%q proves %q = %t, want %t", test.command, test.expected, got, test.want)
		}
	}
	// A failure of the same chain on the same content ends its success.
	results := []CommandResult{
		{Command: "npm ci && npm test", Outcome: CommandOutcomeSuccess, EvidenceEpoch: 1},
		{Command: "npm ci && npm test", Outcome: CommandOutcomeFailure, EvidenceEpoch: 1},
	}
	if got := matchingCommandResultsSince(results, []string{"npm test"}, CommandOutcomeSuccess, repo, 0, policy.CommandMatchExact); len(got) != 0 {
		t.Errorf("a failed chain still counts: %v", got)
	}
}

// The last run of the tests decides, however it was spelled. Only a failed
// chain does not say whether the tests failed.
func TestTheLastRunOfTheSameTestsDecides(t *testing.T) {
	const ok, failed = CommandOutcomeSuccess, CommandOutcomeFailure
	for name, test := range map[string]struct {
		runs []CommandResult
		want bool
	}{
		"plain run fails after a passed chain":   {[]CommandResult{{Command: "npm ci && npm test", Outcome: ok}, {Command: "npm test", Outcome: failed}}, false},
		"other spelling fails after a plain run": {[]CommandResult{{Command: "npm test", Outcome: ok}, {Command: "npm test -- --ci", Outcome: failed}}, false},
		"run with a variable fails":              {[]CommandResult{{Command: "npm test", Outcome: ok}, {Command: "CI=1 npm test", Outcome: failed}}, false},
		"chain fails after a plain run":          {[]CommandResult{{Command: "npm test", Outcome: ok}, {Command: "npm test && git push", Outcome: failed}}, true},
		"chain fails first":                      {[]CommandResult{{Command: "npm test && git push", Outcome: failed}, {Command: "npm test", Outcome: ok}}, true},
		"chain passes after a failed run":        {[]CommandResult{{Command: "npm test", Outcome: failed}, {Command: "npm ci && npm test", Outcome: ok}}, true},
		"last of a sequence fails":               {[]CommandResult{{Command: "npm test", Outcome: ok}, {Command: "npm run lint; npm test", Outcome: failed}}, false},
		"wrapped run fails":                      {[]CommandResult{{Command: "npm test", Outcome: ok}, {Command: "timeout 60 npm test", Outcome: failed}}, false},
		"sequence with another end fails":        {[]CommandResult{{Command: "npm test", Outcome: ok}, {Command: "npm test; npm run lint", Outcome: failed}}, true},
	} {
		for index := range test.runs {
			test.runs[index].EvidenceEpoch = 1
		}
		got := matchingCommandResultsSince(test.runs, []string{"npm test"}, CommandOutcomeSuccess, "/workspace/project", 0, policy.CommandMatchExact)
		if (len(got) > 0) != test.want {
			t.Errorf("%s: %v, want proven=%t", name, got, test.want)
		}
	}
}
