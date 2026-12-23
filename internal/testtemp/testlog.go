package testtemp

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// compactTestLog removes the lines from the test log that cannot change what
// go test decides about a cached result: accesses below root, a directory
// outside of the module that go test does not look at again, and repetitions.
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
	directory := ""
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
