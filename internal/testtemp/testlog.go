package testtemp

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// compactTestLog removes the lines from the test log that cannot change what
// go test decides about a cached result: accesses below root, a directory
// outside of the module that go test does not look at again, repetitions, and the
// state of directories elsewhere. Tests look at those only to resolve a path, and
// a home or a temporary directory changes its time whenever anybody works in it.
// go test resolves every line on its own, so the largest packages would
// otherwise spend most of a cached run there.
func compactTestLog(path, root string) error {
	recorded, err := os.Open(path)
	if err != nil {
		return err
	}
	defer recorded.Close()
	// A partly written list would hide inputs, so it is replaced as a whole.
	next, err := os.CreateTemp(filepath.Dir(path), "testlog-*")
	if err != nil {
		return err
	}
	if err := errors.Join(copyInputs(next, recorded, root), next.Close()); err != nil {
		return errors.Join(err, os.Remove(next.Name()))
	}
	return os.Rename(next.Name(), path)
}

// copyInputs works line by line, because the record of one package can take
// hundreds of megabytes.
func copyInputs(target io.Writer, recorded io.Reader, root string) error {
	lines, kept := bufio.NewReader(recorded), bufio.NewWriter(target)
	seen := map[string]bool{}
	directory, module := "", moduleRoot()
	// The test program itself is part of every cache key, but its place is new
	// in every run.
	program, err := os.Executable()
	if err != nil {
		return err
	}
	for {
		line, err := lines.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if line == "" {
			return kept.Flush()
		}
		operation, name, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		key := line
		switch operation {
		case "chdir":
			// Later relative names mean other files, so every change stays.
			directory = name
			key = ""
		case "open", "stat":
			full := name
			if !filepath.IsAbs(name) {
				full = filepath.Join(directory, name)
				key = directory + "\n" + line
			}
			if full == root || strings.HasPrefix(full, root+string(filepath.Separator)) {
				continue
			}
			if operation == "stat" && changesByItself(full, module) || buildCacheFile.MatchString(full) || full == program {
				continue
			}
		}
		if key != "" && seen[key] {
			continue
		}
		seen[key] = true
		if _, err := kept.WriteString(line); err != nil {
			return err
		}
	}
}

// buildCacheFile is an entry of the Go build cache. The name stands for its
// content, and go renews its time now and then.
var buildCacheFile = regexp.MustCompile(`/[0-9a-f]{2}/[0-9a-f]{64}-[ad]$`)

// changesByItself holds for directories outside of the module and for devices.
func changesByItself(name, module string) bool {
	if !filepath.IsAbs(name) || module == "" || name == module || strings.HasPrefix(name, module+string(filepath.Separator)) {
		return false
	}
	info, err := os.Stat(name)
	return err == nil && !info.Mode().IsRegular()
}

// moduleRoot is the directory with the go.mod above the tests, or empty.
func moduleRoot() string {
	directory, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		if _, err := os.Stat(filepath.Join(directory, "go.mod")); err == nil {
			return directory
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			return ""
		}
		directory = parent
	}
}
