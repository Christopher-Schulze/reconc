package shellcommand

import (
	"slices"
	"testing"
)

func TestReadFiles(t *testing.T) {
	for command, want := range map[string][]string{
		"cat README.md":                           {"README.md"},
		"sed -n '1,200p' docs/a.md":               {"docs/a.md"},
		"sed -n -e 1,20p a.md b.md":               {"a.md", "b.md"},
		"head -n 40 a.md":                         {"a.md"},
		"cd docs && cat a.md":                     {"docs/a.md"},
		"cd docs && nl -ba a.md | sed -n '1,80p'": {"docs/a.md"},
		"cat a.md | head -50":                     {"a.md"},
		"timeout 5 cat 'a b.md'":                  {"a b.md"},
		"pwd; cat a.md; ls":                       {"a.md"},
		"cat -- -a.md":                            {"-a.md"},
		"cat /repo/a.md":                          {"/repo/a.md"},
		"cat a.md | grep x":                       nil,
		"cat a.md > b.md":                         nil,
		"cat a.md | tee b.md":                     nil,
		"sed -i s/a/b/ a.md":                      nil,
		"grep x a.md":                             nil,
		"X=$(cat a.md)":                           nil,
		"cat $FILE":                               nil,
		"cat <<'EOF' > a.md\ntext\nEOF":           nil,
		"echo 'cat a.md'":                         nil,
		"cd $DIR && cat a.md":                     nil,
		"git show HEAD:a.md | cat":                nil,
		"printf x | cat a.md":                     {"a.md"},
		// It surely ran and showed the file.
		"cat a.md && cat b.md":                {"a.md", "b.md"},
		"sed -n 1,50p a.md":                   {"a.md"},
		"sed -n '1,20p;40,60p' a.md":          {"a.md"},
		"sed -n '10,/end/p' a.md":             {"a.md"},
		"sed 's/x/y/' a.md":                   {"a.md"},
		"sed 40q a.md":                        {"a.md"},
		"echo title && cat a.md; ls":          {"a.md"},
		"cd docs && cat a.md; echo; cat b.md": {"docs/a.md", "docs/b.md"},
		"(cd docs && cat a.md)":               {"docs/a.md"},
		"{ cat a.md; }":                       {"a.md"},
		"cat a.md || true":                    {"a.md"},
		"cat a.md 2>/dev/null":                {"a.md"},
		"cat a.md 2>&1":                       {"a.md"},
		"cat a.md >&2":                        {"a.md"},
		"time cat a.md":                       {"a.md"},
		// It may not have run.
		"cat x.md 2>/dev/null || cat a.md": {"x.md"},
		"false && cat a.md; true":          nil,
		"test -f x && cat a.md; true":      nil,
		"cat x.md && cat a.md; true":       {"x.md"},
		"if false; then cat a.md; fi":      nil,
		"for i in 1; do cat a.md; done":    nil,
		"while false; do cat a.md; done":   nil,
		"case x in y) cat a.md;; esac":     nil,
		"show() { cat a.md; }":             nil,
		"exit 0; cat a.md":                 nil,
		"cat a.md &":                       nil,
		// It ran and showed nothing, or only some lines.
		"cat a.md > /dev/null":            nil,
		"cat a.md &> /dev/null":           nil,
		"{ cat a.md; } > /dev/null":       nil,
		"cat a.md | head -50 > /dev/null": nil,
		"sed -n /zzz/p a.md":              nil,
		"sed -n '/a/,$p' a.md":            nil,
		"sed -n 5!p a.md":                 nil,
		"sed 1,200d a.md":                 nil,
		"sed -n -f script a.md":           nil,
		"head -n 0 a.md":                  nil,
		"head -0 a.md":                    nil,
		"cat a.md | head -n 0":            nil,
		"cat a.md | sed -n /zzz/p":        nil,
		"cat a.md | head -c 29000":        {"a.md"},
		"cat a.md | head -n 50":           {"a.md"},
		"sed -n 1,50p a.md | tail -c +9":  {"a.md"},
		"head -c 100 a.md":                {"a.md"},
	} {
		if got := ReadFiles(command); !slices.Equal(got, want) {
			t.Errorf("ReadFiles(%q) = %q, want %q", command, got, want)
		}
	}
}
