package shellcommand

import (
	"strings"
	"testing"
)

func TestReconcExecAndRunnersStartTheirCommand(t *testing.T) {
	for command, want := range map[string]string{
		`reconc exec . -- git clean -fd`:                    "git clean -fd",
		`reconc exec --staged --shell -- 'a && git status'`: "sh -c a && git status|a|git status",
		`./tools/reconc/bin/reconc exec "$R" -- rm x`:       "rm x",
		`reconc exec . -- env A=1 timeout 5 git status`:     "git status",
		`reconc exec . -- git submodule foreach git clean`:  "git submodule foreach git clean|git clean",
		`reconc exec . --shell -- "$X"`:                     "?",
		`reconc exec . -- "$X"`:                             "?",
		`reconc exec .`:                                     "",
		`reconc status .`:                                   "",
		`reconc hook run -- git clean`:                      "",
		`npx --yes -p prettier prettier --check .`:          "prettier --check .",
		`npx "$X" a`:                 "",
		`pnpm --filter web exec tsc`: "tsc",
		`pnpm run exec`:              "",
		`npm run build`:              "",
		`uv run --with x python -m pip install y`:  "python -m pip install y",
		`aws-vault exec prod -- terraform destroy`: "terraform destroy",
		`mise exec node@20 -- npm publish`:         "npm publish",
	} {
		invocations, reason := InvocationsWithReason(command, 8)
		var got []string
		for _, invocation := range invocations {
			if invocation.Forwarded {
				got = append(got, strings.Join(invocation.Words, " "))
			}
		}
		text := strings.Join(got, "|")
		if reason != IncompleteNone {
			text = "?"
		}
		if text != want {
			t.Errorf("%q: %q, want %q", command, text, want)
		}
		if reason == IncompleteNone && len(DirectInvocations(invocations)) != 1 {
			t.Errorf("%q: direct invocations %v", command, DirectInvocations(invocations))
		}
	}
	if matched, uncertain := CompileExpectation("npx prisma migrate reset", 8).Match(Invocation{Words: []string{"ls"}, DynamicWords: []bool{false}}, true, true); matched || uncertain {
		t.Error("a rule that names a runner must not match everything")
	}
}

func TestDenyMatchReadsOptionsInFrontOfTheSubcommandAndBehind(t *testing.T) {
	for _, test := range []struct {
		rule, command string
		want          string
	}{
		{"kubectl delete", "kubectl -n prod delete pod x", "match"},
		{"kubectl delete", `kubectl --context=x -n "$NS" delete pod x`, "match"},
		{"kubectl delete", "kubectl -n delete get pods", ""},
		{"kubectl delete", "kubectl get delete", ""},
		{"kubectl delete", `kubectl "$VERB" x`, "uncertain"},
		{"docker compose down", "docker --context x compose -f a.yml -p y down -v", "match"},
		{"docker compose down", "docker compose -f down up", ""},
		{"npm publish", "npm -w a publish", "match"},
		{"npm publish", "npm --silent run publish", ""},
		{"terraform destroy", "terraform -chdir=infra destroy", "match"},
		{"make deploy", "make -C infra ENV=prod -j4 deploy", "match"},
		{"make deploy", "make -j$(nproc) test", ""},
		{"git push --force", "git push origin main --force", "match"},
		{"git push --force", "git -C x push origin --force main", "match"},
		{"git push --force", `git push origin "$B"`, ""},
		{"git push --force", "git push origin -- --force", ""},
		{"git push --force", "git push --force-with-lease", ""},
		{"git push --force", `git push "$X"`, "uncertain"},
		{"git push --force", `git -C "$D" status`, ""},
		{"git push --force", `for d in /w/*/; do git -C $d status; done`, ""},
		{"git push --force", `for d in $LIST; do git -C $d status; done`, "uncertain"},
		{"make deploy", `for t in lint unit; do make -s $t; done`, ""},
		{"make deploy", `for t in lint deploy; do make -s $t; done`, "match"},
		{"rm -rf", "rm -fr x", "match"},
		{"rm -rf", "rm -r -f x", "match"},
		{"rm -rf", "rm --recursive --force x", "match"},
		{"rm -rf", "rm -Rfv x", "match"},
		{"rm -rf", "rm x -rf", "match"},
		{"rm -rf", "rm -r x", ""},
		{"rm -rf", "rm -f x", ""},
		{"rm -rf", `rm "$D/x"`, ""},
		{"rm -rf", `rm "$X"`, "uncertain"},
		{"rm -rf /", "rm -rf /tmp", ""},
		{"rm -rf /", "rm -f -r /", "match"},
		{"npm install -g", "npm install x -g", "match"},
		{"sed -i", "sed -n p x", ""},
	} {
		invocations, reason := InvocationsWithReason(test.command, 8)
		if reason != IncompleteNone {
			t.Fatalf("%q: %s", test.command, reason)
		}
		// The last turn of a loop decides.
		matched, uncertain := CompileExpectation(test.rule, 8).Match(invocations[len(invocations)-1], true, true)
		got := map[bool]string{true: "match"}[matched]
		if uncertain {
			got = "uncertain"
		}
		if got != test.want {
			t.Errorf("rule %q, command %q: %q, want %q", test.rule, test.command, got, test.want)
		}
		if matched, _ := CompileExpectation(test.rule, 8).Match(invocations[0], true, false); matched && !strings.HasPrefix(test.command, test.rule) {
			t.Errorf("rule %q, command %q: evidence must stay literal", test.rule, test.command)
		}
	}
}
