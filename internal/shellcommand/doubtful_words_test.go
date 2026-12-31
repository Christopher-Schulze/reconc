package shellcommand

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/testtemp"
)

// mayRun reports that a rule against words refuses the command: it finds them, or
// it cannot tell what runs.
func mayRun(command string, words ...string) bool {
	invocations, complete := Invocations(command, 16)
	return !complete || slices.ContainsFunc(invocations, func(invocation Invocation) bool {
		at := 0
		for index := range invocation.Words {
			if at < len(words) && invocation.CouldBe(index, words[at]) {
				at++
			}
		}
		return at == len(words)
	})
}

// A word that can vanish, split, or hold something else never hides a command.
func TestNoDoubtfulWordHidesACommand(t *testing.T) {
	for command, words := range map[string]string{
		`$(which nope) docker system prune`:                        "docker system",
		`$(which nope) git reset --hard`:                           "git reset",
		`T=$(command -v gtimeout); $T git reset --hard`:            "git reset",
		`bash $FOO_DIR -c 'docker system prune'`:                   "docker system",
		`git -C $FOO_DIR log push --force`:                         "git push",
		`: "${EVIL_DIR:=rm -rf build}"; $EVIL_DIR/x`:               "rm -rf",
		`declare "EVIL_DIR=rm -rf build"; $EVIL_DIR/x`:             "rm -rf",
		`builtin read EVIL_DIR <<< "rm -rf build"; $EVIL_DIR/x`:    "rm -rf",
		`export X_DIR='rm -rf build'; bash -c '$X_DIR/ls'`:         "rm -rf",
		`X_DIR='rm -rf build'; eval '$X_DIR/ls'`:                   "rm -rf",
		`: "${X_DIR:=; docker system prune}"; bash -c "ls $X_DIR"`: "docker system",
		`$(dirname "rm -rf build/x")/out`:                          "rm -rf",
		`pwd() { printf 'rm -rf build'; }; $(pwd)/out`:             "rm -rf",
		`find . $(dirname -- -exec/x) docker system prune ';'`:     "docker system",
		`$(command -v trap) 'docker system prune' EXIT`:            "docker system",
		`A=echo; $(command -v eval) A=docker; $A system prune`:     "docker system",
		`"$(printf docker)$(which qqq)" system prune`:              "docker system",
		`X=$(printf docker); Y=$(which qqq); "$X$Y" system prune`:  "docker system",
	} {
		if !mayRun(command, strings.Fields(words)...) {
			t.Errorf("%s passes a rule against %s", command, words)
		}
	}
}

func TestOrdinaryWordsStayClear(t *testing.T) {
	for _, command := range []string{
		`"$(which go)" test ./...`, `GO="$(command -v go)"; "$GO" test ./...`, `git -C $REPO_DIR status`, `git -C $REPO_DIR commit -m x`,
		`git -C "$REPO_DIR" stash push`, `bash "$SCRIPT_DIR/run.sh"`, `bash $SCRIPT_DIR/run.sh`, `cd "$(dirname "$0")/.." && make`,
		`$(git rev-parse --show-toplevel)/scripts/check`, `APP_DIR=/srv/app; bash -c "$APP_DIR/run"`, `cd "$(mktemp -d)" && npm init -y`,
		`$JAVA_HOME/bin/java -version`,
	} {
		if _, complete := Invocations(command, 16); !complete {
			t.Errorf("%s is unclear", command)
		}
	}
}

func TestWritesBehindDirectoryChangesKeepTheirPlace(t *testing.T) {
	for command, want := range map[string]string{
		`cd sub && npm test || rm ../protected.md`:             "protected.md",
		`cd generated && [ -f y ] || touch x`:                  "generated/x",
		`cd generated || touch x`:                              "x",
		`cd /repo && f() { rm protected.md; }; f`:              "/repo/protected.md",
		`cd generated && f() { touch x; }; f`:                  "generated/x",
		`cd sub && eval "echo abcd"; echo x > ../protected.md`: "protected.md",
	} {
		if paths := LiteralWriteTargets(command, 16).Paths; !slices.Contains(paths, want) {
			t.Errorf("%s writes %q, want %s", command, paths, want)
		}
	}
	if targets := LiteralWriteTargets(`f() { touch x; }; cd generated; f`, 16); slices.Contains(targets.Paths, "x") {
		t.Errorf("a function called elsewhere writes %q", targets.Paths)
	}
}

// The turns of nested loops share one budget, also through `bash -c`.
func TestNestedLoopsStayBounded(t *testing.T) {
	list := ""
	for index := range 60 {
		list += fmt.Sprintf(" %d", index)
	}
	command := "echo $a"
	for range 3 {
		quoted := strings.ReplaceAll(command, "'", `'\''`)
		command = "for a in" + list + "; do bash -c '" + quoted + "' $a; done"
	}
	started, err := testtemp.ProcessorTime()
	if err != nil {
		t.Skip(err)
	}
	Invocations(command, 16)
	LiteralWriteTargets(command, 16)
	Invocations(strings.Repeat("pushd sub;", 12_000), 16)
	LiteralWriteTargets(strings.Repeat("pushd sub;", 6_000), 16)
	ended, err := testtemp.ProcessorTime()
	if err != nil {
		t.Fatal(err)
	}
	if used := ended - started; used > 20*time.Second {
		t.Fatalf("the analysis used %s of processor time", used)
	} else {
		t.Log(used)
	}
}
