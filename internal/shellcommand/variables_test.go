package shellcommand

import (
	"slices"
	"strings"
	"testing"
)

func TestLiteralVariablesNameTheExecutable(t *testing.T) {
	for command, want := range map[string]string{
		`S=tools; $S/check x`:                   "tools/check x",
		"S=tools\n\"${S}\"/check":               "tools/check",
		`S=tools && $S/check && ${S}/other`:     "tools/check|tools/other",
		`A=/opt; B=$A/bin; $B/go test`:          "/opt/bin/go test",
		`S=a; S=b; $S/x`:                        "b/x",
		`T=git; $T clean -fdx`:                  "git clean -fdx",
		`S=tools; for f in a; do $S/x $f; done`: "tools/x $f",
		`set -eu; S=tools; $S/x`:                "set -eu|tools/x",
		`export K=1; S=tools; $S/x`:             "tools/x",
		`S=tools; sh -c 'S=x; $S/y'`:            "sh -c S=x; $S/y|x/y",
		// The value is not certain, so the executable stays unknown.
		`$S/x`:                             "?",
		`$HOME/bin/x a`:                    "$DIRECTORY/x a",
		`cd /tmp && S=tools; $S/x; $S`:     "cd /tmp|tools/x|tools",
		`mkdir a && S=tools; $S/x`:         "mkdir a|$DIRECTORY/x",
		`if a; then S=tools; fi; $S/x`:     "a|$DIRECTORY/x",
		`S=a; f() { S=b; }; f; $S/x`:       "f|$DIRECTORY/x",
		`mkdir a && S=tools; $S x`:         "mkdir a ?",
		`S=a; . ./env; $S/x`:               ". ./env|$DIRECTORY/x",
		`D=$(mktemp -d); $D/x`:             "mktemp -d|$DIRECTORY/x",
		`D=$(cat list); $D/x`:              "cat list ?",
		`D=$(cat list); "$D/x" b`:          "cat list|$DIRECTORY/x b",
		`"$(pwd)/x"`:                       "$DIRECTORY/x|pwd",
		`S="git clean "; $S/x`:             "?",
		`IFS=/; $HOME/x`:                   "?",
		`read HOME; $HOME/x`:               "read HOME ?",
		`$UNKNOWN/x`:                       "?",
		`$HOME/$X`:                         "?",
		`$HOME/a*`:                         "?",
		`$HOMEX/bin/x`:                     "?",
		`S=tools $S x`:                     "?",
		`false && S=tools; $S x`:           "false ?",
		`true || S=tools; $S x`:            "true ?",
		`(S=tools); $S x`:                  "?",
		`if a; then S=tools; fi; $S x`:     "a ?",
		`S=a; if b; then S=c; fi; $S x`:    "b ?",
		`S=a; for S in b c; do $S/x; done`: "?",
		`S=a; read S; $S/x`:                "read S ?",
		`S=a; unset S; $S x`:               "unset S ?",
		`S=a; eval S=b; $S/x`:              "eval S=b ?",
		`S=a; f() { S=b; }; f; $S x`:       "f ?",
		`declare -u S; S=a; $S x`:          "?",
		`S=a; : ${S:=b}; S+=c; $S/x`:       ": ${S:=b} ?",
		`S=a; printf -v S b; $S/x`:         "printf -v S b ?",
		`S=a; echo $((S=1)); $S x`:         "echo $((S = 1)) ?",
		`IFS=/; S=a/b; $S/x`:               "?",
		`S='a b'; $S`:                      "?",
		`S='*'; $S`:                        "?",
		`S=$(which go); $S test`:           "which go ?",
		`RANDOM=5; $RANDOM x`:              "?",
		`path=/bin; $path x`:               "?",
		`S=a & $S x`:                       "?",
		`S=a; echo x 3>&1 {S}>out; $S x`:   "echo x ?",
	} {
		invocations, reason := InvocationsWithReason(command, 8)
		var got []string
		for _, invocation := range invocations {
			got = append(got, strings.Join(invocation.Words, " "))
		}
		text := strings.Join(got, "|")
		if reason == IncompleteDynamicCommand {
			text = strings.TrimSpace(text + " ?")
		} else if reason != IncompleteNone {
			text = string(reason)
		}
		if text != want {
			t.Errorf("%s\n got %s\nwant %s", command, text, want)
		}
	}
}

func TestShellProgramText(t *testing.T) {
	for command, want := range map[string]string{
		`bash scripts/run.sh "$FILE"`:          "",
		`bash -n "$FILE"`:                      "?",
		`bash -n check.sh "$FILE"`:             "",
		`bash -euo pipefail ./s.sh "$A"`:       "",
		`bash -O extglob +o posix ./s.sh "$A"`: "",
		`bash --rcfile x ./s.sh "$A"`:          "",
		`sh ./x.sh $(pwd)`:                     "pwd",
		`bash run.sh -c`:                       "",
		`bash -c 'git status' "$A"`:            "git status",
		`bash -lc 'git status'`:                "git status",
		`bash -c -e 'git status'`:              "git status",
		`bash -eo pipefail -c 'git status'`:    "git status",
		`bash -co pipefail 'git status'`:       "git status",
		`bash $HOME/x.sh -c "$A"`:              "",
		`cd a && S=b; bash $S/x.sh $A`:         "cd a",
		`bash "$ANY/x.sh"`:                     "",
		`bash $ANY/x.sh`:                       "?",
		`bash "$SCRIPT"`:                       "?",
		`bash $OPTIONS run.sh`:                 "?",
		`bash -c "$TEXT"`:                      "?",
		`bash -c`:                              "?",
		"bash <<'EOF'\ngit status\nEOF":        "git status",
		"bash -s x <<EOF\ngit status $A\nEOF":  "git status $A",
		"sh <<< 'git status'":                  "git status",
		"bash run.sh <<EOF\ngit status\nEOF":   "",
		"cat <<EOF\ngit status\nEOF":           "",
		`exec > out.log 2>&1; git status`:      "git status",
		`exec -a`:                              "?",
	} {
		invocations, reason := InvocationsWithReason(command, 8)
		got := ""
		for _, invocation := range invocations {
			if !isShell(invocation.Words[0]) && invocation.Words[0] != "exec" && invocation.Words[0] != "cat" {
				got = strings.Join(invocation.Words, " ")
			}
		}
		if reason != IncompleteNone {
			got = "?"
		}
		if got != want {
			t.Errorf("%q: %q (%s), want %q", command, got, reason, want)
		}
	}
}

func TestStartedCommandsAreFound(t *testing.T) {
	for command, want := range map[string]string{
		`{git,clean,-fdx}`:                     "git clean -fdx",
		`rm {a,b}`:                             "rm a b",
		`rm "{a,b}"`:                           "rm {a,b}",
		`echo x | xargs git clean`:             `git clean "$@"`,
		`git submodule foreach git clean -fdx`: "git clean -fdx",
		`git submodule foreach --recursive 'git clean -fdx'`: "git clean -fdx",
		`git -C x bisect run sh -c 'git clean -f'`:           "git clean -f",
		`git rebase main -x 'git clean -f'`:                  "git clean -f",
		`git rebase --exec='git clean -f' main`:              "git clean -f",
		`ionice -c 3 git clean`:                              "git clean",
		`caffeinate -is -t 5 git clean`:                      "git clean",
		`arch -x86_64 git clean`:                             "git clean",
		`gtimeout 5 git clean`:                               "git clean",
		`script -q /dev/null git clean`:                      "git clean",
		`script -qc 'git clean' out`:                         "git clean",
		`script -q --command='git clean' out`:                "git clean",
	} {
		invocations, reason := InvocationsWithReason(command, 8)
		if reason != IncompleteNone || !slices.ContainsFunc(invocations, func(invocation Invocation) bool { return strings.Join(invocation.Words, " ") == want }) {
			t.Errorf("%s: %v (%s), want %s", command, invocations, reason, want)
		}
	}
	for _, command := range []string{`./re*c x`, `{a,b}{1..99999} x`, `{a..z} x`, `ionice --unknown git`} {
		if _, reason := InvocationsWithReason(command, 8); reason != IncompleteDynamicCommand {
			t.Errorf("%s: %q", command, reason)
		}
	}
	for _, command := range []string{`[ -f x ]`, `ls *.go`, `script out`} {
		if _, reason := InvocationsWithReason(command, 8); reason != IncompleteNone {
			t.Errorf("%s: %q", command, reason)
		}
	}
}

func TestEnvironmentChangesReachLaterCommands(t *testing.T) {
	for command, want := range map[string]bool{
		"git status": false, "git status; A=x git status": true, "export LD_PRELOAD=./e.so; ls": true, "PATH=./bin; ls": true,
	} {
		invocations, _ := InvocationsWithReason(command, 8)
		if got := slices.ContainsFunc(invocations, func(invocation Invocation) bool { return invocation.EnvironmentChanged }); got != want {
			t.Errorf("%s: %t, want %t", command, got, want)
		}
	}
}
