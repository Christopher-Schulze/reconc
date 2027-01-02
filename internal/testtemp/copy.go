package testtemp

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"reconc.dev/reconc/internal/boundedio"
)

// CopyTree copies what lies in the directory from into the directory to, with its modes and
// times. A test can start from a state that another test made, but only in the same place: a
// state mostly names where it is.
func CopyTree(t testing.TB, from, to string) {
	t.Helper()
	type entryTimes struct {
		path string
		info fs.FileInfo
	}
	var directories []entryTimes
	err := filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, relative)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			directories = append(directories, entryTimes{target, info})
			return os.MkdirAll(target, 0o700)
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case !info.Mode().IsRegular():
			return fmt.Errorf("%s is no regular file", relative)
		}
		body, err := boundedio.ReadRegularFile(path, maxTestFile)
		if err != nil {
			return err
		}
		if err := os.WriteFile(target, body, 0o600); err != nil {
			return err
		}
		if err := os.Chmod(target, info.Mode().Perm()); err != nil {
			return err
		}
		return os.Chtimes(target, info.ModTime(), info.ModTime())
	})
	if err != nil {
		t.Fatalf("copy %s: %v", from, err)
	}
	for index := len(directories) - 1; index >= 0; index-- {
		directory := directories[index]
		if err := os.Chmod(directory.path, directory.info.Mode().Perm()); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(directory.path, directory.info.ModTime(), directory.info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
}
