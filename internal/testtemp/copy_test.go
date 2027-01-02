package testtemp

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestCopyTreeKeepsModesTimesAndLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("modes and links of Unix")
	}
	from, to, earlier := t.TempDir(), t.TempDir(), time.Unix(1_700_000_000, 0)
	if err := os.Mkdir(filepath.Join(from, "closed"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{"closed/private": 0o400, "run.sh": 0o755} {
		path := filepath.Join(from, name)
		if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, earlier, earlier); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("run.sh", filepath.Join(from, "link")); err != nil {
		t.Fatal(err)
	}
	closed := filepath.Join(from, "closed")
	if err := os.Chmod(closed, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(closed, 0o700)
		_ = os.Chmod(filepath.Join(to, "closed"), 0o700)
	})
	CopyTree(t, from, to)
	for _, name := range []string{"closed", "closed/private", "run.sh", "link"} {
		want, err := os.Lstat(filepath.Join(from, name))
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.Lstat(filepath.Join(to, name))
		if err != nil {
			t.Fatal(err)
		}
		if got.Mode() != want.Mode() || name != "link" && !got.ModTime().Equal(want.ModTime()) {
			t.Errorf("%s: %v %v, want %v %v", name, got.Mode(), got.ModTime(), want.Mode(), want.ModTime())
		}
	}
	if body, err := os.ReadFile(filepath.Join(to, "link")); err != nil || string(body) != "run.sh" {
		t.Errorf("link: %q %v", body, err)
	}
}
