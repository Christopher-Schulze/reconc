package shellcommand

import (
	"strings"
	"testing"
)

// FuzzAnalysesNeverPanic also pins what every caller relies on: one flag per
// word, known parts for all words or none, and no command behind an incomplete
// result that a repeated analysis would not find.
func FuzzAnalysesNeverPanic(f *testing.F) {
	for _, seed := range []string{
		`cd d && for f in a "$b"; do git -C "$f" clean > $f; done`,
		`S=a T=$S/b; export U=${T:-x}; "$U/x" {a,b}* $(git rev-parse --show-toplevel)`,
		"cat <<EOF | bash -c \"cd $PWD\" & f() { \"$@\"; }\n$(x)\nEOF\n",
		`reconc exec "$R" --shell -- 'trap "rm $x" EXIT'; npx -p a b; timeout -k5 "$T" sudo -nu x env - A=1 find "$D" -exec x {} +`,
		`if a; then cd b; elif c; then pushd d; else popd; fi; case $x in a) cd -;; esac; while cd x; do :; done`,
		`git --git-dir="$D" -C a mv b c; xargs -I{} -P "$N" sh -c 'rm {}'; watch -n1 'a|b'; [[ -n $(cd x) ]]`,
		`for a in 1 2; do for b in $a 3; do $a$b; done; done; ((a++)); let x=1; {fd}>x echo; coproc y; time z`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, command string) {
		if len(command) > 4096 {
			return
		}
		invocations, reason := InvocationsWithReason(command, 6)
		again, _ := InvocationsWithReason(command, 6)
		if len(again) != len(invocations) {
			t.Fatalf("%q: %d and %d invocations", command, len(invocations), len(again))
		}
		for _, invocation := range invocations {
			if len(invocation.Words) == 0 || len(invocation.Words) != len(invocation.DynamicWords) || invocation.DynamicWords[0] {
				t.Fatalf("%q: %+v", command, invocation)
			}
			if invocation.KnownParts != nil && len(invocation.KnownParts) != len(invocation.Words) {
				t.Fatalf("%q: %+v", command, invocation)
			}
			for _, rule := range fuzzRules {
				rule.Match(invocation, true, true)
				rule.Match(invocation, false, true)
				rule.Match(invocation, true, false)
			}
		}
		targets := LiteralWriteTargets(command, 6)
		for _, target := range targets.Paths {
			if target == "" {
				t.Fatalf("%q: empty target in %+v", command, targets)
			}
		}
		if (reason == IncompleteUnparsable || reason == IncompleteHiddenText && len(invocations) == 0) && (targets.Complete || len(targets.Paths) > 0) {
			t.Fatalf("%q: targets of an unparsable command: %+v", command, targets)
		}
		SuccessfulCalls(command)
		StripTrailingRedirects(command)
		ExtendsSuccessArguments(command, strings.TrimRight(command[:len(command)/2], " "))
		HasFileWriteRedirect(command)
	})
}

var fuzzRules = []CompiledExpectation{
	CompileExpectation("git push --force", 8), CompileExpectation("rm -rf", 8), CompileExpectation("kubectl delete", 8),
	CompileExpectation("npx a b", 8), CompileExpectation("make", 8), CompileExpectation("/bin/x -a b", 8),
}
