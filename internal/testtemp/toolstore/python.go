package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// pytestKey covers a run of pytest for a project that only computes. Reconc can observe the
// results. Then output is the log of its observer, the one file that such a run writes.
func pytestKey(arguments []string) (digest, output string, err error) {
	if len(arguments) < 2 || arguments[0] != "-m" || arguments[1] != "pytest" {
		return "", "", real("command")
	}
	if err := pytestArguments(arguments[2:]); err != nil {
		return "", "", err
	}
	log := os.Getenv("RECONC_CASE_LOG")
	root, err := os.Getwd()
	if err != nil {
		return "", "", err
	}
	key := sha256.New()
	fmt.Fprintf(key, "pytest 1 %q %q\n", arguments, root)
	scriptEnvironment(key)
	for _, place := range filepath.SplitList(os.Getenv("PYTHONPATH")) {
		if filepath.IsAbs(place) && (log == "" || place != filepath.Dir(log)) {
			return "", "", real("PYTHONPATH", place)
		}
	}
	if log == "" {
		if err := pythonTree(key, root); err != nil {
			return "", "", err
		}
		return hex.EncodeToString(key.Sum(nil)[:20]), "", nil
	}
	// What Reconc loads into Python lies beside its log.
	beside, err := os.Open(filepath.Dir(log))
	if err != nil {
		return "", "", err
	}
	files, err := beside.ReadDir(maxTreeFiles)
	if err := errors.Join(err, beside.Close()); err != nil {
		return "", "", err
	}
	if len(files) == maxTreeFiles {
		return "", "", real("size")
	}
	slices.SortFunc(files, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	for _, file := range files {
		switch {
		case file.Name() == "reconc_entry.py":
			// Its functions write who entered them.
			return "", "", real("marks")
		case file.Name() == filepath.Base(log):
			// The run writes it, see beforePytest.
		case !file.IsDir():
			content, err := fileDigest(filepath.Join(filepath.Dir(log), file.Name()))
			if err != nil {
				return "", "", err
			}
			fmt.Fprintf(key, "beside %q %s\n", file.Name(), content)
		}
	}
	if err := pythonTree(key, root); err != nil {
		return "", "", err
	}
	return hex.EncodeToString(key.Sum(nil)[:20]), log, nil
}

// beforePytest returns an error for what a run finds and also leaves behind, so the key cannot
// tell: a log, to which the observer would append, what pytest remembers, and files that Python
// compiled. It takes those for a source that changed within the same second and has the same size.
func beforePytest() error {
	if log := os.Getenv("RECONC_CASE_LOG"); log != "" {
		if _, err := os.Lstat(log); err == nil {
			return real("a log that exists")
		}
	}
	return filepath.WalkDir(".", func(name string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() && leftByPython(entry.Name()) {
			return real("left behind", filepath.ToSlash(name))
		}
		return err
	})
}

// leftByPython names the directories that Python and pytest write beside the sources.
func leftByPython(name string) bool { return name == "__pycache__" || name == ".pytest_cache" }

// pytestArguments accepts what selects tests and nothing that asks for an earlier run.
func pytestArguments(arguments []string) error {
	for index := 0; index < len(arguments); index++ {
		argument := arguments[index]
		switch {
		case slices.Contains([]string{"-q", "-v", "-vv", "-x", "--collect-only"}, argument):
		case argument == "-k" && index+1 < len(arguments):
			index++
		case argument == "-p" && index+1 < len(arguments) && arguments[index+1] == "no:cacheprovider":
			index++
		case !strings.HasPrefix(argument, "-") && filepath.IsLocal(strings.Split(argument, "::")[0]):
		default:
			return real("argument", argument)
		}
	}
	return nil
}

var (
	// pythonActs are words that could do more than compute, or the same in another way next time.
	pythonActs = regexp.MustCompile(`\b(open|exec|eval|compile|__import__|importlib|os|sys|time|datetime|date|random|secrets|uuid|subprocess|threading|multiprocessing|concurrent|asyncio|socket|signal|gc|weakref|inspect|id|hash|set|frozenset|input|globals|locals|vars|breakpoint|pathlib|Path|shutil|tempfile|tmp_path|tmp_path_factory|tmpdir|capfd|capfdbinary|monkeypatch|pytester|environ|resource|ctypes|platform|getpass|__file__|__del__|xdist|object)\b|\{[^{}:\n]+,[^{}:\n]*\}`)
	pythonFrom = regexp.MustCompile(`\bfrom\s+(\.*[\w.]*)\s+import\b`)
	pythonLoad = regexp.MustCompile(`(?:^|[;:\s])import\s+([\w., \t]+)`)
	// pythonSafe are modules that only compute from what they are given.
	pythonSafe = []string{"pytest", "unittest", "functools", "dataclasses", "enum", "typing", "math", "collections", "itertools", "contextlib", "json", "re", "string", "decimal", "fractions", "operator", "abc", "copy", "textwrap", "__future__"}
)

func pythonTree(key interface{ Write([]byte) (int, error) }, root string) error {
	count, size := 0, int64(0)
	sources := map[string][]byte{}
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if entry.IsDir() {
			if relative == ".git" || relative == ".reconc" || leftByPython(entry.Name()) {
				return fs.SkipDir
			}
			fmt.Fprintf(key, "directory %q\n", relative)
			return nil
		}
		if !entry.Type().IsRegular() {
			return real("link", relative)
		}
		body, err := readFile(name)
		if err != nil {
			return err
		}
		if count, size = count+1, size+int64(len(body)); count > maxTreeFiles || size > maxTreeBytes {
			return real("size")
		}
		fmt.Fprintf(key, "file %q %x\n", relative, sha256.Sum256(body))
		if path.Ext(relative) == ".py" {
			sources[relative] = body
		} else if slices.Contains([]string{"pytest.ini", "tox.ini", "setup.cfg", "pyproject.toml", ".pytest.ini"}, path.Base(relative)) && (strings.Contains(string(body), "-n") || strings.Contains(string(body), "-p") || strings.Contains(string(body), "cov")) {
			return real("settings", relative)
		}
		return nil
	})
	if err != nil {
		return err
	}
	own := func(module string) bool {
		first, _, _ := strings.Cut(module, ".")
		if first == "" {
			// A relative import stays in its package.
			return true
		}
		for name := range sources {
			if parts := strings.Split(strings.TrimSuffix(name, ".py"), "/"); slices.Contains(parts, first) {
				return true
			}
		}
		return false
	}
	for name, body := range sources {
		if word := pythonActs.Find(body); word != nil {
			return real("python", name, string(word))
		}
		var modules []string
		for _, found := range pythonFrom.FindAllSubmatch(body, -1) {
			modules = append(modules, string(found[1]))
		}
		for _, found := range pythonLoad.FindAllSubmatch(pythonFrom.ReplaceAll(body, nil), -1) {
			for _, one := range strings.Split(string(found[1]), ",") {
				if fields := strings.Fields(one); len(fields) > 0 {
					modules = append(modules, fields[0])
				}
			}
		}
		for _, module := range modules {
			first, _, _ := strings.Cut(module, ".")
			if !slices.Contains(pythonSafe, first) && !own(module) {
				return real("module", module)
			}
		}
	}
	return nil
}

// address is where an object of Python lies. Messages of pytest mostly name one.
var address = regexp.MustCompile(`\b0x[0-9a-f]{6,16}\b`)

// newAddresses moves all objects of an answer to other addresses, as in every run of Python. What
// reads the messages has to see that they are the same in spite of it.
func newAddresses() func([]byte) []byte {
	distance := uint64(time.Now().UnixNano()/1000%0xfff+1) << 16
	return func(text []byte) []byte {
		return address.ReplaceAllFunc(text, func(found []byte) []byte {
			place, err := strconv.ParseUint(string(found[2:]), 16, 64)
			if err != nil {
				return found
			}
			return fmt.Appendf(nil, "0x%x", place+distance)
		})
	}
}

// pytestAnswered tells that the tests ran to their end, and that what they say is the same in the
// next run except for addresses. A mock names itself by a number.
func pytestAnswered(found answer, log string) bool {
	if !slices.Contains([]int{0, 1, 5}, found.Exit) {
		return false
	}
	var body []byte
	if log != "" {
		var err error
		if body, err = readFile(log); err != nil {
			return false
		}
	}
	return !strings.Contains(string(found.Stdout)+string(found.Stderr)+string(body), " id=") && (found.Exit != 1 || failedItself("python", found))
}
