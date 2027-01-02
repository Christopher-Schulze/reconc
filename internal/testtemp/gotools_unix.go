//go:build unix

package testtemp

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/boundedio"
)

//go:embed toolstore/*.go
var toolstoreFiles embed.FS

// toolstoreSource returns the files of the stand-in and a digest of them.
func toolstoreSource() (files map[string][]byte, digest [sha256.Size]byte, err error) {
	entries, err := toolstoreFiles.ReadDir("toolstore")
	if err != nil {
		return nil, digest, err
	}
	files, all := map[string][]byte{}, sha256.New()
	for _, entry := range entries {
		body, err := toolstoreFiles.ReadFile("toolstore/" + entry.Name())
		if err != nil {
			return nil, digest, err
		}
		files[entry.Name()] = body
		fmt.Fprintf(all, "%s %d\n%s", entry.Name(), len(body), body)
	}
	return files, [sha256.Size]byte(all.Sum(nil)), nil
}

// RealToolsEnv turns the stand-in for the linker off when it is set.
const RealToolsEnv = "RECONC_TEST_REAL_GO_TOOLS"

// pytestEnv names the Python that has pytest.
const pytestEnv = "RECONC_TEST_PYTEST"

// reuseGoTools puts a Go installation before the one of the machine that is the same except
// for its linker, which does not link the same inputs twice, see toolstore. The programs lie
// in the cache directory of the user. Without an installation of the usual form everything
// stays as it is.
func reuseGoTools(root string) error {
	if os.Getenv(RealToolsEnv) != "" {
		return nil
	}
	program, err := exec.LookPath("go")
	if err != nil {
		return nil
	}
	if program, err = filepath.EvalSymlinks(program); err != nil {
		return nil
	}
	installed := filepath.Dir(filepath.Dir(program))
	tools := filepath.Join("pkg", "tool", runtime.GOOS+"_"+runtime.GOARCH)
	version, err := boundedio.ReadFile(filepath.Join(installed, "VERSION"), maxTestFile)
	if err != nil || !exists(filepath.Join(installed, tools, "link")) {
		return nil
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil
	}
	files, source, err := toolstoreSource()
	if err != nil {
		return err
	}
	id := sha256.Sum256(append(append([]byte(installed+"\n"), version...), source[:]...))
	store := filepath.Join(cache, "reconc-test-links", hex.EncodeToString(id[:8]))
	stand, err := toolstore(program, store, files)
	if err != nil {
		return fmt.Errorf("build the stand-in for the linker: %w", err)
	}

	own := filepath.Join(root, "go-program")
	ownTools := filepath.Join(own, tools)
	if err := errors.Join(os.MkdirAll(ownTools, 0o700), linkEntries(installed, own, "pkg"),
		linkEntries(filepath.Join(installed, "pkg"), filepath.Join(own, "pkg"), "tool"),
		linkEntries(filepath.Join(installed, tools), ownTools, "link")); err != nil {
		return err
	}
	// The stand-in lies here itself: without the store everything runs for real.
	if err := placeFile(stand, filepath.Join(ownTools, "link")); err != nil {
		return err
	}
	for name, target := range map[string]string{"real": filepath.Join(installed, tools), "store": store} {
		if err := os.Symlink(target, filepath.Join(ownTools, name)); err != nil {
			return err
		}
	}
	// The stand-in finds the rest from its own place, so it lies here itself and is no link.
	answers := filepath.Join(root, "go-answers", "bin")
	if err := os.MkdirAll(answers, 0o700); err != nil {
		return err
	}
	if err := errors.Join(placeFile(stand, filepath.Join(answers, "go")), os.Symlink(filepath.Join(installed, "bin", "gofmt"), filepath.Join(answers, "gofmt"))); err != nil {
		return err
	}
	usedStore = store
	// Jest, Vitest, npm and npx are scripts that start node by its name.
	if node, err := exec.LookPath("node"); err == nil {
		if node, err = filepath.EvalSymlinks(node); err == nil {
			if err := errors.Join(os.Symlink(node, filepath.Join(own, "node")), placeFile(stand, filepath.Join(answers, "node"))); err != nil {
				return err
			}
		}
	}
	if python := os.Getenv(pytestEnv); filepath.IsAbs(python) && exists(python) {
		place := filepath.Join(root, "go-answers", "pytest", "python")
		if err := errors.Join(os.Mkdir(filepath.Dir(place), 0o700), placeFile(stand, place), os.Symlink(python, filepath.Join(own, "pytest-python")), os.Setenv(pytestEnv, place)); err != nil {
			return err
		}
	}
	return os.Setenv("PATH", answers+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// placeFile gives a program a second place, as a second name where that works.
func placeFile(from, to string) error {
	if os.Link(from, to) == nil {
		return nil
	}
	body, err := boundedio.ReadFile(from, maxTestFile)
	if err != nil {
		return err
	}
	return os.WriteFile(to, body, 0o700)
}

// exists asks the system itself. go test would take the file for an input of the tests.
func exists(path string) bool {
	var info syscall.Stat_t
	return syscall.Stat(path, &info) == nil
}

// usedStore is the store of this process.
var usedStore string

// boundStore lets the store drop what is too much, so it never grows for longer than one package.
func boundStore() error {
	if usedStore == "" || !exists(filepath.Join(usedStore, "toolstore")) {
		return nil
	}
	if output, err := boundedexec.CombinedOutput(exec.Command(filepath.Join(usedStore, "toolstore"), "trim", usedStore), maxTestOutput); err != nil {
		return fmt.Errorf("drop old programs: %w: %s", err, output)
	}
	return nil
}

func trimmedLongAgo(marker string) bool {
	descriptor, err := syscall.Open(marker, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return true
	}
	file := os.NewFile(uintptr(descriptor), marker)
	defer file.Close()
	info, err := file.Stat()
	return err != nil || time.Since(info.ModTime()) > 24*time.Hour
}

// linkEntries links everything in one directory into another except for some names.
func linkEntries(from, to string, except ...string) error {
	entries, err := boundedio.ReadDir(from, 4096)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.Contains("\x00"+strings.Join(except, "\x00")+"\x00", "\x00"+entry.Name()+"\x00") {
			continue
		}
		if err := os.Symlink(filepath.Join(from, entry.Name()), filepath.Join(to, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

// toolstore builds the stand-in once for each Go version and each text of its source, and
// lets it drop old programs once a day.
func toolstore(goProgram, store string, files map[string][]byte) (string, error) {
	program := filepath.Join(store, "toolstore")
	if exists(program) {
		if trimmedLongAgo(filepath.Join(store, "trimmed")) {
			if output, err := boundedexec.CombinedOutput(exec.Command(program, "trim", store), maxTestOutput); err != nil {
				return "", fmt.Errorf("drop old programs: %w: %s", err, output)
			}
		}
		return program, nil
	}
	if err := os.MkdirAll(store, 0o700); err != nil {
		return "", err
	}
	source, err := os.MkdirTemp(store, "build-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(source)
	built := filepath.Join(source, "toolstore")
	files["go.mod"] = []byte("module toolstore\n\ngo 1.27\n")
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(source, name), body, 0o600); err != nil {
			return "", err
		}
	}
	command := exec.Command(goProgram, "build", "-trimpath", "-o", built, ".")
	command.Dir = source
	command.Env = append(BuildEnvironment(), "CGO_ENABLED=0", "GOFLAGS=", "GOWORK=off", "PWD="+source)
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, output.Bytes())
	}
	return program, os.Rename(built, program)
}
