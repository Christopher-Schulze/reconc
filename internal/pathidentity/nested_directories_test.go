package pathidentity

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func writeNestedFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestNestedDirectoriesResolveLikeOnePathAlone compares every identity of a
// shared resolver with the one a fresh resolution returns, for trees reached
// through real and symlinked directories.
func TestNestedDirectoriesResolveLikeOnePathAlone(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	paths := []string{}
	for module := range 4 {
		for file := range 3 {
			relative := filepath.Join("src", fmt.Sprintf("module%d", module), "internal", fmt.Sprintf("file%d.go", file))
			writeNestedFile(t, filepath.Join(real, relative))
			paths = append(paths, filepath.Join(real, relative))
			paths = append(paths, filepath.Join(real, "src", fmt.Sprintf("module%d", module), "missing", "new.go"))
		}
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	inner := filepath.Join(real, "src", "alias")
	if err := os.Symlink(filepath.Join(real, "src", "module1"), inner); err != nil {
		t.Fatal(err)
	}
	for _, path := range append([]string(nil), paths...) {
		relative, err := filepath.Rel(real, path)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, filepath.Join(link, relative))
	}
	paths = append(paths, filepath.Join(inner, "internal", "file0.go"), filepath.Join(link, "src", "alias", "internal", "file1.go"))
	for _, listed := range []bool{false, true} {
		resolver := NewProspectiveResolver()
		got := make([]string, len(paths))
		resolve := func() error {
			for index, path := range paths {
				identity, err := resolver.Resolve(path)
				if err != nil {
					return err
				}
				got[index] = identity
			}
			return nil
		}
		run := resolver.WithConfirmedSpellings
		if listed {
			run = resolver.WithListedParents
		}
		if err := run(resolve); err != nil {
			t.Fatal(err)
		}
		for index, path := range paths {
			want, err := ResolveProspective(path)
			if err != nil {
				t.Fatal(err)
			}
			if got[index] != want {
				t.Errorf("listed=%t: %s resolved to %s, alone to %s", listed, path, got[index], want)
			}
		}
	}
}

// TestSwappedDirectoryIdentityIsNotReused replaces a directory whose identity
// an earlier resolution proved with a symlink that leaves the tree.
func TestSwappedDirectoryIdentityIsNotReused(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeNestedFile(t, filepath.Join(base, "seed.go"))
	writeNestedFile(t, filepath.Join(base, "tree", "a", "one.go"))
	writeNestedFile(t, filepath.Join(base, "tree", "b", "two.go"))
	writeNestedFile(t, filepath.Join(base, "outside", "b", "two.go"))
	writeNestedFile(t, filepath.Join(base, "outside", "a", "one.go"))
	tree := filepath.Join(base, "tree")

	resolver := NewProspectiveResolver()
	// The first existing path of a resolver is not used to learn directories.
	if _, err := resolver.Resolve(os.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.Resolve(filepath.Join(tree, "a", "one.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tree, filepath.Join(base, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "outside"), tree); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	got, err := resolver.Resolve(filepath.Join(tree, "b", "two.go"))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(base, "outside", "b", "two.go"); got != want {
		t.Fatalf("swapped directory resolved to %s, want %s", got, want)
	}
}
