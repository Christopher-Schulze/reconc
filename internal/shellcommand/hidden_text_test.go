package shellcommand

import (
	"slices"
	"testing"
)

// Every command here runs rm in at least one shell, although a parser can take it
// for the text of a document, for a comment, or for something else.
func TestNoTextHidesACommand(t *testing.T) {
	for _, command := range []string{
		"cat <<E\n\\\nE\nrm -rf d",
		"cat <<E\n\\\nE\nrm -rf d\nE",
		"cat <<E\nx\n\\\nE\nrm -rf d",
		"cat <<-E\n\t\\\n\tE\nrm -rf d",
		"cat <<EF\nE\\\nF\nrm -rf d",
		"cat <<EF\nE\\\nF\nrm -rf d\nEF",
		"cat <<$\nx\n$\nrm -rf d",
		"cat <<E$\nx\nE$\nrm -rf d",
		"cat <<$'E\\x46'\nx\nEF\nrm -rf d",
		"cat <<A <<B\nA\n\\\nB\nrm -rf d",
		"echo $(cat <<E)\nrm -rf d",
		"echo $(cat <<E)\nrm -rf d\nE",
		"echo \"$(cat <<E)\"\nrm -rf d\nE",
		"x=$(cat <<E)\nrm -rf d",
		"echo <(cat <<E)\nrm -rf d\nE",
		"echo `cat <<E`\nrm -rf d",
		"sh -c 'cat <<E\n\\\nE\nrm -rf d'",
		"eval 'cat <<E\n\\\nE\nrm -rf d'",
		"cat <<E >out\n\\\nE\nrm -rf d",
		"echo a # c \\\nrm -rf d",
		"a=(x)#; rm -rf d",
		"a=(x a[1])#; rm -rf d",
		"S=ls; S=rm export X=1; $S -rf d",
		"S=ls; S=rm export X; $S -rf d",
		"S=ls; if true; then S=rm export X=1; fi; $S -rf d",
		"sh -c 'S=ls; S=rm export X=1; $S -rf d'",
		"S=safe; exec {S[0]}>out; $S -rf d",
		"echo $(>out ! rm -rf d)",
		"cat <<M; case a in a)\nM\nesac\nrm -rf d\nM",
		"cat <<M; (\nM\n:)\nrm -rf d\nM",
		"cat <<M && (\nM\n:)\nrm -rf d\nM",
		"cat <<M; a=(\nM\n)\nrm -rf d\nM",
		"cat <<M; ((1+\nM\n))\nrm -rf d\nM",
		"cat <<A <<M; (\nx\nA\nM\n:)\nrm -rf d\nM",
		"cat <<E\rF\nx\nE\rF\nrm -rf d\nE",
		"cat <<\rE\nx\n\rE\nrm -rf d\nE",
		"echo a\r#; rm -rf d",
		"echo a\\\r\nrm -rf d",
		"echo `cat <<EF\nE\\\\\nF\nrm -rf d\nEF`",
		"sh <<X\ncat <<EF\nE\\\\\nF\nrm -rf d\nEF\nX",
		"a=(x)\\\n#; rm -rf d",
		"a=()\\\n\\\n#; rm -rf d",
		"{,rm} -rf d",
		"repeat 3 rm -rf d",
		"{rm -rf d}",
		"noglob rm -rf d",
		"echo a 2>&-# '\nrm -rf d #'",
		"2>&-rm -rf d",
		">&-rm -rf d",
		"<&-rm -rf d",
		"a[\"`echo \\\"x; rm -rf d; y\\\"`\"]=1",
		"echo ${a[\"`echo \\\"x; rm -rf d; y\\\"`\"]}",
		"nocorrect rm -rf d",
		"A=1 - rm -rf d",
		"=rm -rf d",
		"eval -- rm -rf d",
		"eval -- 'rm -rf d'",
	} {
		invocations, complete := Invocations(command, 16)
		if complete && !slices.ContainsFunc(invocations, func(invocation Invocation) bool {
			return len(invocation.Words) > 1 && invocation.CouldBe(0, "rm") && invocation.CouldBe(1, "-rf")
		}) {
			t.Errorf("%q passes a rule against rm -rf", command)
		}
	}
	for _, command := range []string{"go test ./... <<E\n\\\nE\ntrue", "go test ./... <<E\n\\\nE\ntrue\nE", "go test ./... <<$\n$\ntrue"} {
		if calls := SuccessfulCalls(command); len(calls) > 0 && calls[0].Alone {
			t.Errorf("%q counts as one call: %+v", command, calls)
		}
		if stripped, ok := StripTrailingRedirects(command); ok && stripped == "go test ./..." {
			t.Errorf("%q is reduced to %q", command, stripped)
		}
	}
}

func TestDocumentsStayReadable(t *testing.T) {
	for command, words := range map[string]string{
		"cat <<EOF\nx\nEOF":                                             "cat",
		"cat <<EOF\nx\nEOF\n":                                           "cat",
		"cat <<EOF\nEOF\ngit status":                                    "status",
		"cat <<'EOF'\n$x `y`\nEOF\ngit status":                          "status",
		"cat <<\"EOF\"\nx\nEOF\ngit status":                             "status",
		"cat <<\\EOF\nx\nEOF\ngit status":                               "status",
		"cat <<\"E$\"\nx\nE$\ngit status":                               "status",
		"cat <<-EOF\n\tx\n\tEOF\ngit status":                            "status",
		"cat <<EOF\r\nx\r\nEOF\r\ngit status":                           "status",
		"cat <<A <<'B'\nx\nA\ny\nB\ngit status":                         "status",
		"cat <<EOF\n EOF\nEOF \nxEOF\nEOF\ngit status":                  "status",
		"cat <<EOF\none \\\ntwo\n$x ${y} $(pwd)\nEOF\ngit status":       "status",
		"(cat <<EOF)\nx\nEOF\ngit status":                               "status",
		"cat <<EOF | tee a && git status\nx\nEOF":                       "status",
		"git commit -m \"$(cat <<'EOF'\nText.\n\nMore.\nEOF\n)\"":       "commit",
		"git add a && git commit -F - <<'EOF'\nText # 1\nEOF\ngit push": "push",
		"cat <<EOF \\\n  >out\nx\nEOF\ngit status":                      "status",
		"cat <<A >a && cat <<B >b\nx\nA\ny\nB\ngit status":              "status",
		"for one in a; do\ncat <<EOF\nx\nEOF\ndone\ngit status":         "status",
		"printf %s {a,b} {,c}\r\ngit status":                            "status",
		"if ! git status; then echo a; fi":                              "status",
		"exec 2>&- 3<&1 4>&3-; git status":                              "status",
		"a[1]=x; a[\"$b\"]=y; echo \"${a[$c]}\" `date`; git status":     "status",
		"a=(x y) # list\ngit status":                                    "status",
		"export X=1; git status":                                        "status",
		"exec {out}>file; git status":                                   "status",
		"cat jobs | xargs -P 4 -I{} bash -c '{}'; git status":           "status",
		"find . -name a -exec sh -c '{}' \\;; git status":               "status",
	} {
		invocations, complete := Invocations(command, 16)
		found := false
		for _, invocation := range invocations {
			for _, word := range invocation.Words {
				found = found || word == words
			}
		}
		if !complete || !found {
			t.Errorf("%q: complete %t, found %s %t", command, complete, words, found)
		}
	}
}
