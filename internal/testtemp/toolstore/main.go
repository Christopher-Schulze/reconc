// Command toolstore stands in for the linker of Go, the go command and Node while tests run.
//
// The go command keeps what it compiled, but links a test again every time. The tests do that
// more than a thousand times for projects of a few lines, mostly for content that an earlier
// test or run had. A linker only computes its output from its inputs, so the program is the
// same for the same inputs. The stand-in links once and copies the program after that. What is
// linked still runs every time. A call that it does not know goes to the real linker. What the
// go command repeats is in answers.go, and what Node repeats in scripts.go.
//
// Beside it lie real, a link to the directory of the real tools, and store, a link to the
// kept programs of this Go version.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/flate"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

var errUnknown = errors.New("no call that can be repeated")

func main() {
	if len(os.Args) == 3 && os.Args[1] == "trim" && filepath.Base(os.Args[0]) == "toolstore" {
		if err := trim(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if name := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe"); name == "go" || name == "node" || name == "python" {
		// The caller names the program as it likes, so its own place tells where the rest is.
		program, err := os.Executable()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		installed := filepath.Join(filepath.Dir(program), "..", "..", "go-program")
		tools, err := filepath.Glob(filepath.Join(installed, "pkg", "tool", "*", "store"))
		if err != nil || len(tools) != 1 {
			fmt.Fprintln(os.Stderr, "toolstore: no store beside", program)
			os.Exit(1)
		}
		if name != "go" {
			if _, _, isHelper, _ := helperKey(os.Args[1:]); isHelper {
				program := filepath.Join(installed, "node")
				if name == "python" {
					program = pytestPython(installed)
				}
				os.Exit(question{key: func(arguments []string) (string, string, error) {
					key, output, _, err := helperKey(arguments)
					return key, output, err
				}, lasting: helperAnswered}.ask(program, tools[0], os.Args[1:]))
			}
		}
		if name == "node" {
			os.Exit(question{key: func(arguments []string) (string, string, error) {
				key, err := scriptKey(arguments)
				return key, "", err
			}, lasting: func(found answer, _ string) bool { return found.Exit == 0 || failedItself("node", found) }}.ask(filepath.Join(installed, "node"), tools[0], os.Args[1:]))
		}
		if name == "python" {
			before := beforePytest()
			os.Exit(question{key: func(arguments []string) (string, string, error) {
				key, log, err := pytestKey(arguments)
				if err == nil {
					err = before
				}
				return key, log, err
			}, lasting: pytestAnswered, renew: newAddresses()}.ask(pytestPython(installed), tools[0], os.Args[1:]))
		}
		// On Linux go takes the place of its program file, where every link to it is resolved, and
		// would use the real linker.
		if err := os.Setenv("GOROOT", installed); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(goCommand(filepath.Join(installed, "bin", "go"), tools[0], os.Args[1:]))
	}
	directory := filepath.Dir(os.Args[0])
	real := filepath.Join(directory, "real", filepath.Base(os.Args[0]))
	key := sha256.New()
	environment(key)
	output, err := linkInputs(key, os.Args[1:])
	if err != nil {
		os.Exit(run(real, os.Args[1:], os.Stdout, os.Stderr))
	}
	kept := filepath.Join(directory, "store", "link-"+hex.EncodeToString(key.Sum(nil)[:20]))
	if unpack(kept, output) == nil {
		// The time tells when the program was used last.
		now := time.Now()
		_ = os.Chtimes(kept, now, now)
		return
	}
	var messages bytes.Buffer
	code := run(real, os.Args[1:], &messages, &messages)
	_, _ = os.Stderr.Write(messages.Bytes())
	if code == 0 && messages.Len() == 0 {
		// Without room for it the program is not kept. The call is still right.
		_ = keep(kept, output)
	}
	os.Exit(code)
}

// pytestPython returns the Python of pytest. Its environment finds itself by the path of the program.
func pytestPython(installed string) string {
	interpreter, err := os.Readlink(filepath.Join(installed, "pytest-python"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	return interpreter
}

// spent is the processor time of the real program, for the log.
var spent time.Duration

func run(real string, arguments []string, stdout, stderr io.Writer) int {
	command := exec.Command(real, arguments...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, stdout, stderr
	err := command.Run()
	if command.ProcessState != nil {
		spent = command.ProcessState.UserTime() + command.ProcessState.SystemTime()
	}
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exit.ExitCode()
	}
	fmt.Fprintln(stderr, err)
	return 1
}

// runEnv numbers a run of the tests that takes nothing from an earlier one.
const runEnv = "RECONC_TEST_GO_RUN"

// environment adds the settings that can change what the linker does.
func environment(key hash.Hash) {
	ignored := []string{"GO", "GOCACHE", "GOENV", "GOFLAGS", "GOGC", "GOMAXPROCS", "GOMEMLIMIT", "GOMODCACHE", "GOPATH", "GOTMPDIR"}
	entries := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(ignored, name) || !strings.HasPrefix(name, "GO") && !strings.HasPrefix(name, "CGO_") && name != "CC" && name != "CXX" && name != "MACOSX_DEPLOYMENT_TARGET"
	})
	slices.Sort(entries)
	fmt.Fprintf(key, "%q %q\n", entries, os.Getenv(runEnv))
}

// linkInputs adds everything that decides about a linked program and returns its path.
func linkInputs(key hash.Hash, arguments []string) (string, error) {
	output, packages := "", ""
	if len(arguments) == 0 {
		return "", errUnknown
	}
	archive := arguments[len(arguments)-1]
	for index := 0; index < len(arguments)-1; index++ {
		switch arguments[index] {
		case "-o":
			index++
			output = arguments[index]
		case "-importcfg":
			index++
			packages = arguments[index]
		default:
			fmt.Fprintf(key, "%q\n", arguments[index])
		}
	}
	if output == "" || packages == "" {
		return "", errUnknown
	}
	file, err := os.Open(packages)
	if err != nil {
		return "", err
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		rest, isPackage := strings.CutPrefix(lines.Text(), "packagefile ")
		if !isPackage {
			fmt.Fprintln(key, lines.Text())
			continue
		}
		name, path, _ := strings.Cut(rest, "=")
		if name == "runtime/cgo" {
			// The linker of the system takes part, and its inputs are not named here.
			return "", errUnknown
		}
		content, err := contentOf(path)
		if err != nil {
			return "", err
		}
		fmt.Fprintln(key, name, content)
	}
	if err := lines.Err(); err != nil {
		return "", err
	}
	content, err := contentOf(archive)
	fmt.Fprintln(key, content)
	return output, err
}

// contentOf identifies a file by its content, which is also its name in the build cache.
func contentOf(path string) (string, error) {
	if name, cached := strings.CutSuffix(filepath.Base(path), "-d"); cached && len(name) == 2*sha256.Size {
		return name, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

const (
	maxAge  = 4 * 24 * time.Hour
	maxSize = 384 << 20
	// maxAnswerFile is less than any program has.
	maxAnswerFile = 256 << 10
	maxKept       = 1 << 17
	// maxFile is more than any program or file of a test has.
	maxFile = 128 << 20
)

func readFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readAll(file)
}

func readAll(source io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(source, maxFile+1))
	if err == nil && len(body) > maxFile {
		err = errors.New("too large")
	}
	return body, err
}

// trimEarlier removes the stores of other versions of Go and of the stand-ins that nobody
// used for some days. The file trimmed tells when a store was in use.
func trimEarlier(store string) error {
	others, err := filepath.Glob(filepath.Join(filepath.Dir(store), "*", "trimmed"))
	if err != nil {
		return err
	}
	for _, marker := range others {
		if info, err := os.Lstat(marker); err != nil || filepath.Dir(marker) == store || time.Since(info.ModTime()) < maxAge {
			continue
		}
		if err := os.RemoveAll(filepath.Dir(marker)); err != nil {
			return err
		}
	}
	return nil
}

// trim removes the programs and answers that nobody used for some days, and the programs that
// were not used for the longest time while all of them together are too large. An answer is small
// and saves more, so it only goes with its age.
func trim(store string) error {
	directory, err := os.Open(store)
	if err != nil {
		return err
	}
	entries, err := directory.ReadDir(maxKept)
	if err := errors.Join(err, directory.Close()); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	var kept []fs.FileInfo
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() && (strings.HasPrefix(entry.Name(), "link-") || strings.HasPrefix(entry.Name(), "answer-")) {
			kept = append(kept, info)
		}
	}
	// A program of go test -c saves the compiler as well, so a link goes before it.
	linked := func(info fs.FileInfo) int {
		if strings.HasPrefix(info.Name(), "link-") {
			return 1
		}
		return 0
	}
	slices.SortFunc(kept, func(a, b fs.FileInfo) int {
		return cmp.Or(linked(a)-linked(b), b.ModTime().Compare(a.ModTime()))
	})
	size := int64(0)
	for _, info := range kept {
		program := info.Size() > maxAnswerFile
		if program {
			size += info.Size()
		}
		if program && size > maxSize || time.Since(info.ModTime()) > maxAge {
			if err := os.Remove(filepath.Join(store, info.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	if err := trimEarlier(store); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(store, "trimmed"), nil, 0o600)
}

func keep(kept, output string) error {
	temporary := fmt.Sprintf("%s.%d", kept, os.Getpid())
	defer os.Remove(temporary)
	if err := pack(output, temporary); err != nil {
		return err
	}
	return os.Rename(temporary, kept)
}

// pack keeps a program with less than half of its size. Its digest comes last and tells a
// damaged one.
func pack(program, kept string) error {
	body, err := readFile(program)
	if err != nil {
		return err
	}
	var packed bytes.Buffer
	writer, err := flate.NewWriter(&packed, flate.BestSpeed)
	if err != nil {
		return err
	}
	if _, err := writer.Write(body); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	sum := sha256.Sum256(body)
	return os.WriteFile(kept, append(packed.Bytes(), sum[:]...), 0o600)
}

func unpack(kept, program string) error {
	packed, err := readFile(kept)
	if err != nil {
		return err
	}
	if len(packed) < sha256.Size {
		return io.ErrUnexpectedEOF
	}
	end := len(packed) - sha256.Size
	body, err := readAll(flate.NewReader(bytes.NewReader(packed[:end])))
	if err != nil {
		return err
	}
	if sum := sha256.Sum256(body); !bytes.Equal(sum[:], packed[end:]) {
		return errors.New("damaged program")
	}
	return os.WriteFile(program, body, 0o755)
}
