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
		"head -n 40 a.md":                         {"40", "a.md"},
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
	} {
		if got := ReadFiles(command); !slices.Equal(got, want) {
			t.Errorf("ReadFiles(%q) = %q, want %q", command, got, want)
		}
	}
}
