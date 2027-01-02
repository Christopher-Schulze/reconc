package testtemp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompactTestLogKeepsEveryInput(t *testing.T) {
	const root = "/private/tmp/reconc-go-test-internal-x-0"
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	module, entry := moduleRoot(), strings.Repeat("0a", 32)
	for _, test := range []struct{ name, log, want string }{
		{"empty", "# test log\n", "# test log\n"},
		{"below the root", "# test log\nopen " + root + "/a/b\nstat " + root + "\nopen /repo/a\n", "# test log\nopen /repo/a\n"},
		{"same prefix, other directory", "# test log\nopen " + root + "2/a\n", "# test log\nopen " + root + "2/a\n"},
		{"repetitions", "# test log\nopen /repo/a\ngetenv HOME\nopen /repo/a\nstat /repo/a\ngetenv HOME\n", "# test log\nopen /repo/a\ngetenv HOME\nstat /repo/a\n"},
		{"relative names after a change of directory", "# test log\nopen a\nchdir /repo/b\nopen a\nopen a\nchdir /repo/c\nopen a\n",
			"# test log\nopen a\nchdir /repo/b\nopen a\nchdir /repo/c\nopen a\n"},
		{"relative below the root", "# test log\nchdir " + root + "/x\nopen a\nopen ../../../../repo/a\n",
			"# test log\nchdir " + root + "/x\nopen ../../../../repo/a\n"},
		{"directories and devices elsewhere", "# test log\nstat /\nstat /dev/null\nopen /\nstat /repo/gone\nstat " + module + "/internal\nstat " + module + "/go.mod\nstat /bin/sh\n",
			"# test log\nopen /\nstat /repo/gone\nstat " + module + "/internal\nstat " + module + "/go.mod\nstat /bin/sh\n"},
		{"entries of the build cache", "# test log\nopen /c/0a/" + entry + "-d\nopen /c/0a/" + entry + "\n", "# test log\nopen /c/0a/" + entry + "\n"},
		{"the test program", "# test log\nopen " + program + "\nopen " + program + "2\n", "# test log\nopen " + program + "2\n"},
		{"variable that names the root", "# test log\ngetenv " + root + "/a\n", "# test log\ngetenv " + root + "/a\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			path := filepath.Join(directory, "testlog.txt")
			if err := os.WriteFile(path, []byte(test.log), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := compactTestLog(path, root); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != test.want {
				t.Fatalf("log = %q, %v; want %q", got, err, test.want)
			}
			if entries, err := os.ReadDir(directory); err != nil || len(entries) != 1 {
				t.Fatalf("left %d files, %v", len(entries), err)
			}
		})
	}
}
