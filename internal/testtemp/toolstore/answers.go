package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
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

// answer is what a go command said.
type answer struct {
	Exit   int
	Stdout []byte
	// Program tells that the call wrote a file: the program of `go test -c`, or the log of the
	// observer in pytest. It lies beside the answer.
	Program bool
	// Stderr is empty when the caller reads both in one place. Stdout holds them in order then.
	Stderr []byte
}

const (
	maxTreeFiles = 400
	maxTreeBytes = 32 << 20
	maxAnswer    = 4 << 20
	// A longer run is about time.
	maxAnswerTime = time.Minute
)

// goCommand answers `go test` and `go vet` for a project that it had before with the same
// call, if nothing but the project decides the answer. That holds if its code only computes:
// no clock, files, processes, network, goroutines or packages from elsewhere. What a project
// imports and does is read from its source in every call. Everything else runs.
func goCommand(program, store string, arguments []string) int {
	return question{key: callKey, lasting: func(found answer, _ string) bool { return found.Exit == 0 || failedItself("go", found) }}.ask(program, store, arguments)
}

// question is a kind of call that can have an answer.
type question struct {
	// key covers everything that decides about the answer, or returns an error if that cannot be
	// told. output is the file that the call writes.
	key func(arguments []string) (key, output string, err error)
	// lasting tells that the next run would say the same.
	lasting func(found answer, output string) bool
	// renew gives a text what is another one in every run. It is nil when there is no such thing.
	renew func(text []byte) []byte
}

// ask gives the kept answer of a call, or runs it and keeps what it says.
func (one question) ask(program, store string, arguments []string) int {
	passOn := func() int { return run(program, arguments, os.Stdout, os.Stderr) }
	key, output, err := one.key(arguments)
	if err != nil {
		code := passOn()
		note(store, "real: "+err.Error(), arguments)
		return code
	}
	outInfo, outErr := os.Stdout.Stat()
	errInfo, errErr := os.Stderr.Stat()
	together := outErr == nil && errErr == nil && os.SameFile(outInfo, errInfo)
	kept := filepath.Join(store, fmt.Sprintf("answer-%s-%s-%t", key, identity(program), together))
	var found answer
	if body, err := readFile(kept); err == nil && json.Unmarshal(body, &found) == nil &&
		(!found.Program || unpack(kept+"-program", output) == nil) {
		note(store, "answer", arguments)
		now := time.Now()
		_ = os.Chtimes(kept, now, now)
		if one.renew != nil {
			found.Stdout, found.Stderr = one.renew(found.Stdout), one.renew(found.Stderr)
			if found.Program {
				if body, err := readFile(output); err != nil || os.WriteFile(output, one.renew(body), 0o600) != nil {
					fmt.Fprintln(os.Stderr, "toolstore: cannot write", output)
					return 1
				}
			}
		}
		_, _ = os.Stdout.Write(found.Stdout)
		_, _ = os.Stderr.Write(found.Stderr)
		return found.Exit
	}
	var stdout, stderr bytes.Buffer
	started := time.Now()
	var errors io.Writer = &stderr
	if together {
		errors = &stdout
	}
	found.Exit = run(program, arguments, &stdout, errors)
	found.Stdout, found.Stderr = stdout.Bytes(), stderr.Bytes()
	_, _ = os.Stdout.Write(found.Stdout)
	_, _ = os.Stderr.Write(found.Stderr)
	note(store, "first", arguments)
	again, _, err := one.key(arguments)
	switch {
	case err != nil || again != key:
		// A run that changed its project is no computation.
		note(store, "not kept: the project changed", arguments)
	case found.Exit < 0 || len(found.Stdout)+len(found.Stderr) >= maxAnswer || time.Since(started) >= maxAnswerTime:
		note(store, "not kept: too long", arguments)
	case !one.lasting(found, output):
		said := found.Stdout
		if len(said) > 300 {
			said = said[:300]
		}
		note(store, fmt.Sprintf("not kept: %q", said), arguments)
	default:
		if _, err := os.Lstat(output); err == nil && output != "" {
			if pack(output, kept+"-program") != nil {
				return found.Exit
			}
			found.Program = true
		}
		if body, err := json.Marshal(found); err == nil {
			temporary := fmt.Sprintf("%s.%d", kept, os.Getpid())
			if os.WriteFile(temporary, body, 0o600) != nil || os.Rename(temporary, kept) != nil {
				_ = os.Remove(temporary)
			}
		}
	}
	return found.Exit
}

// identity tells one version of a program from the next one.
func identity(program string) string {
	path, err := filepath.EvalSymlinks(program)
	if err != nil {
		return "unknown"
	}
	info, err := os.Stat(path)
	if err != nil {
		return "unknown"
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%q %d %d", path, info.Size(), info.ModTime().UnixNano()))
	return hex.EncodeToString(sum[:4])
}

// failedItself tells that the project is the reason for a failure: its tests ran and failed, or
// every message of the compiler is about a line of the project. A build can also fail because of
// a full disk or a build cache that somebody empties at this moment, which says nothing about the
// project. The messages for that are too many to know them all, so any other one has no answer.
func failedItself(program string, found answer) bool {
	output := string(found.Stdout) + string(found.Stderr)
	has := func(text string) bool { return strings.Contains(output, text) }
	if program == "go" {
		broken := !has("--- FAIL: ") || slices.ContainsFunc([]string{"[build failed]", "[setup failed]", "build-fail"}, has)
		if broken && !onlyOwnLines(output) {
			return false
		}
	}
	machine := []string{"go-build", "$WORK", "no space left", "too many open files", "resource temporarily unavailable", "cannot allocate memory", "signal: ", "input/output error", "internal compiler error",
		"heap out of memory", "ENOSPC", "EMFILE", "ENFILE", "ENOENT", "Cannot find ", "MODULE_NOT_FOUND"}
	for _, name := range []string{"GOCACHE", "GOROOT"} {
		if place := os.Getenv(name); place != "" {
			machine = append(machine, place)
		}
	}
	return !slices.ContainsFunc(machine, has)
}

// ownLine is a message about a line of a file in the directory of the call or below it.
var ownLine = regexp.MustCompile(`^(?:vet: )?(?:\./)?[\w-][\w./-]*\.go:\d+:\d+: (.*)$`)

// onlyOwnLines tells that go, its compiler or vet reported errors in lines of the project and
// nothing else. A package that cannot be loaded is no such error, because its reason lies elsewhere.
func onlyOwnLines(output string) bool {
	found := false
	for line := range strings.Lines(output) {
		line = strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(line, "{") {
			var event struct{ Action, Output string }
			if json.Unmarshal([]byte(line), &event) != nil {
				return false
			}
			if event.Action != "build-output" && event.Action != "output" {
				continue
			}
			line = strings.TrimRight(event.Output, "\r\n")
		}
		own := ownLine.FindStringSubmatch(line)
		switch {
		case own != nil:
			if strings.Contains(strings.TrimSuffix(own[1], " imported and not used"), "import") || strings.Contains(own[1], "package ") && strings.Contains(own[1], " is not in ") || strings.Contains(own[1], "module") || strings.Contains(own[1], "open ") {
				return false
			}
			found = true
		case line == "", strings.HasPrefix(line, "# "), strings.HasPrefix(line, "\t"), strings.HasPrefix(line, "FAIL"), strings.HasPrefix(line, "ok  \t"), strings.HasPrefix(line, "?   \t"), strings.HasSuffix(line, "too many errors"):
		default:
			return false
		}
	}
	return found
}

// real says why a call needs the real command.
func real(reason string, details ...string) error {
	return errors.New(strings.TrimSpace(reason + " " + strings.Join(details, " ")))
}

// note adds a line to the file log in the store if somebody put one there, to see what runs.
func note(store, what string, arguments []string) {
	file, err := os.OpenFile(filepath.Join(store, "log"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return
	}
	defer file.Close()
	fmt.Fprintf(file, "%s\t%.3f\t%q\t%s\n", what, spent.Seconds(), arguments, os.Getenv("GOFLAGS"))
}

// callKey covers everything that decides about the answer, or returns an error. output is the
// program that the call writes.
func callKey(arguments []string) (digest, output string, err error) {
	if len(arguments) == 0 || arguments[0] != "test" && arguments[0] != "vet" {
		return "", "", real("command")
	}
	directory, err := os.Getwd()
	if err != nil {
		return "", "", err
	}
	root := directory
	for !isFile(filepath.Join(root, "go.mod")) {
		if root == filepath.Dir(root) {
			return "", "", real("no module")
		}
		root = filepath.Dir(root)
	}
	for above := root; ; above = filepath.Dir(above) {
		if isFile(filepath.Join(above, "go.work")) {
			return "", "", real("workspace")
		}
		if above == filepath.Dir(above) {
			break
		}
	}
	key := sha256.New()
	fmt.Fprintf(key, "1 %q %q %q\n", arguments[0], directory, root)
	saved, err := splitFlags(os.Getenv("GOFLAGS"))
	if err != nil {
		return "", "", err
	}
	if _, err := knownFlags(key, saved, false); err != nil {
		return "", "", err
	}
	if output, err = knownFlags(key, arguments[1:], true); err != nil {
		return "", "", err
	}
	if output != "" {
		output = filepath.Join(directory, output)
	}
	goEnvironment(key)
	// A program that is only compiled runs nothing of it, like vet.
	digest, err = treeKey(key, root, output, arguments[0] == "test" && output == "")
	return digest, output, err
}

func isFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && !info.IsDir()
}

// splitFlags reads GOFLAGS: fields with spaces between them, each in quotes if it has a space.
func splitFlags(text string) ([]string, error) {
	var flags []string
	for {
		text = strings.TrimLeft(text, " \t\r\n")
		if text == "" {
			return flags, nil
		}
		if text[0] == '\'' || text[0] == '"' {
			end := strings.IndexByte(text[1:], text[0])
			if end < 0 {
				return nil, real("GOFLAGS")
			}
			flags, text = append(flags, text[1:end+1]), text[end+2:]
			continue
		}
		flag, rest, _ := strings.Cut(text, " ")
		flags, text = append(flags, flag), rest
	}
}

var (
	plainFlags  = []string{"v", "failfast", "short", "json", "nilfunc", "cover", "trimpath"}
	valuedFlags = []string{"run", "skip", "count", "p", "parallel", "tags", "timeout", "vet", "cpu", "mod"}
)

func knownFlags(key io.Writer, flags []string, separate bool) (output string, err error) {
	compiles := false
	for index := 0; index < len(flags); index++ {
		flag := flags[index]
		fmt.Fprintf(key, "%q\n", flag)
		if !strings.HasPrefix(flag, "-") {
			if !separate || filepath.IsAbs(flag) || strings.Contains(flag, "..") && !strings.HasSuffix(flag, "...") || strings.HasPrefix(flag, "../") || strings.HasSuffix(flag, ".go") {
				return "", real("package", flag)
			}
			continue
		}
		name, value, joined := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(flag, "-"), "-"), "=")
		switch {
		case name == "toolexec" && joined:
			// The wrapper that Reconc gives to go. Its text decides what it does.
			content, err := fileDigest(strings.Trim(value, `"'`))
			if err != nil {
				return "", real("toolexec", value)
			}
			fmt.Fprintln(key, content)
		case name == "c" && !joined && separate:
			compiles = true
		case name == "o" && !joined && separate && index+1 < len(flags) && filepath.IsLocal(flags[index+1]):
			index++
			output = flags[index]
			fmt.Fprintf(key, "%q\n", output)
		case slices.Contains(plainFlags, name):
		case slices.Contains(valuedFlags, name):
			if !joined {
				if !separate || index+1 == len(flags) {
					return "", real("flag", flag)
				}
				index++
				fmt.Fprintf(key, "%q\n", flags[index])
			}
		default:
			return "", real("flag", flag)
		}
	}
	if compiles != (output != "") {
		return "", real("flag -c")
	}
	return output, nil
}

// goEnvironment adds what go, the tools that it starts and the testing package read.
func goEnvironment(key io.Writer) {
	entries := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return name == "GO" || !strings.HasPrefix(name, "GO") && !strings.HasPrefix(name, "CGO_") && !strings.HasPrefix(name, "LC_") &&
			!slices.Contains([]string{"CC", "CXX", "AR", "PKG_CONFIG", "LANG", "TERM", "NO_COLOR", "TZ"}, name)
	})
	slices.Sort(entries)
	fmt.Fprintf(key, "%q %q\n", entries, os.Getenv(runEnv))
	saved := os.Getenv("GOENV")
	if saved == "" {
		if directory, err := os.UserConfigDir(); err == nil {
			saved = filepath.Join(directory, "go", "env")
		}
	}
	content, _ := fileDigest(saved)
	fmt.Fprintln(key, content)
}

// treeKey adds every file of the module. With code set the code has to be a computation.
func treeKey(key interface {
	io.Writer
	Sum([]byte) []byte
}, root, output string, code bool) (string, error) {
	files, size := 0, int64(0)
	var modules []string
	var needed map[string]bool
	sources := map[string][]byte{}
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if relative == ".git" || relative == ".reconc" {
				return fs.SkipDir
			}
			fmt.Fprintf(key, "directory %q\n", relative)
			return nil
		}
		if name == output {
			// The call writes it anew.
			return nil
		}
		if !entry.Type().IsRegular() {
			return real("link", relative)
		}
		body, err := readFile(name)
		if err != nil {
			return err
		}
		if files, size = files+1, size+int64(len(body)); files > maxTreeFiles || size > maxTreeBytes {
			return real("size")
		}
		sum := sha256.Sum256(body)
		fmt.Fprintf(key, "file %q %x\n", relative, sum)
		switch {
		case path.Base(relative) == "go.mod":
			// The packages of another module below this one do not belong to it.
			name, needs, err := ownModules(body)
			if relative == "go.mod" {
				modules, needed = append(modules, name), needs
			}
			return err
		case strings.HasSuffix(relative, ".go"):
			sources[relative] = body
		case slices.Contains([]string{".c", ".cc", ".cpp", ".cxx", ".m", ".h", ".s", ".S", ".syso", ".f", ".swig"}, path.Ext(relative)):
			return real("no Go source", relative)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	for name, here := range needed {
		// Its code lies in the project, so it is read and is part of the key like the rest.
		if !here && !isFile(filepath.Join(root, "vendor", "modules.txt")) {
			return "", real("module", name)
		}
		modules = append(modules, name)
	}
	for name, body := range sources {
		if err := computes(name, body, modules, code); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(key.Sum(nil)[:20]), nil
}

// ownModules returns the name of a module and the modules that it needs, each with whether its
// code lies in a directory of the project.
func ownModules(body []byte) (string, map[string]bool, error) {
	module, needed, block := "", map[string]bool{}, ""
	for line := range strings.Lines(string(body)) {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch {
		case block != "" && fields[0] == ")":
			block = ""
			continue
		case len(fields) == 2 && fields[1] == "(" && (fields[0] == "require" || fields[0] == "replace"):
			block = fields[0]
			continue
		case block != "":
			fields = append([]string{block}, fields...)
		}
		switch {
		case len(fields) == 2 && fields[0] == "module":
			module = strings.Trim(fields[1], `"`)
		case len(fields) == 2 && fields[0] == "go":
		case len(fields) == 3 && fields[0] == "require":
			if _, known := needed[fields[1]]; !known {
				needed[fields[1]] = false
			}
		case fields[0] == "replace" && len(fields) > 3 && fields[len(fields)-2] == "=>" && strings.HasPrefix(fields[len(fields)-1], "./") && !strings.Contains(fields[len(fields)-1], ".."):
			needed[fields[1]] = true
		default:
			return "", nil, real("go.mod", fields[0])
		}
	}
	if module == "" {
		return "", nil, real("go.mod")
	}
	return module, needed, nil
}

// pure are packages that only compute from what they are given.
var pure = []string{"bufio", "bytes", "cmp", "container/heap", "container/list", "embed", "encoding/base64", "encoding/binary", "encoding/hex", "encoding/json",
	"errors", "fmt", "go/ast", "go/parser", "go/token", "html", "io", "maps", "math", "math/bits", "path", "reflect", "regexp", "slices", "sort", "strconv",
	"strings", "sync", "testing", "text/template", "html/template", "unicode", "unicode/utf8"}

// computes returns an error if a file could do more than that.
func computes(name string, body []byte, modules []string, code bool) error {
	file, err := parser.ParseFile(token.NewFileSet(), name, body, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		// A file that does not parse is never part of a program.
		return nil
	}
	for _, one := range file.Imports {
		imported, err := strconv.Unquote(one.Path.Value)
		if err != nil || imported == "C" {
			return real("cgo")
		}
		if code && imported == "os" && one.Name == nil && onlyReadsProject(file) {
			continue
		}
		if code && !slices.Contains(pure, imported) && !slices.ContainsFunc(modules, func(module string) bool { return imported == module || strings.HasPrefix(imported, module+"/") }) {
			return real("import", imported)
		}
	}
	if !code {
		// vet reads the code and runs nothing of it.
		return nil
	}
	for _, group := range file.Comments {
		for _, comment := range group.List {
			if strings.HasPrefix(comment.Text, "//go:linkname") {
				return real("linkname")
			}
		}
	}
	does := false
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.GoStmt, *ast.SelectStmt:
			does = true
		case *ast.SelectorExpr:
			// These depend on order, time or the machine, or read the input.
			does = does || slices.Contains([]string{"Parallel", "RunParallel", "TempDir", "ArtifactDir", "Chdir", "Deadline", "Context", "Loop", "Elapsed", "AllocsPerRun", "Benchmark", "Scan", "Scanln", "Scanf"}, node.Sel.Name)
		case *ast.BasicLit:
			// An address is another one in every run.
			does = does || node.Kind == token.STRING && strings.Contains(node.Value, "%p")
		}
		return !does
	})
	if does {
		return real("source", name)
	}
	return nil
}

// onlyReadsProject tells that a file uses os for nothing but ending the program and reading
// files that it names and that lie beside it or below. Those are part of the key.
func onlyReadsProject(file *ast.File) bool {
	allowed := map[*ast.Ident]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		call, isCall := node.(*ast.CallExpr)
		if !isCall {
			return true
		}
		selector, isSelector := call.Fun.(*ast.SelectorExpr)
		if !isSelector {
			return true
		}
		name, isName := selector.X.(*ast.Ident)
		if !isName || name.Name != "os" {
			return true
		}
		switch selector.Sel.Name {
		case "Exit":
			allowed[name] = true
		case "ReadFile":
			if len(call.Args) != 1 {
				break
			}
			if text, isText := call.Args[0].(*ast.BasicLit); isText {
				read, err := strconv.Unquote(text.Value)
				parts := strings.Split(filepath.ToSlash(read), "/")
				allowed[name] = err == nil && filepath.IsLocal(read) && !slices.ContainsFunc(parts, func(part string) bool { return strings.HasPrefix(part, ".") })
			}
		}
		return true
	})
	only := true
	ast.Inspect(file, func(node ast.Node) bool {
		if name, isName := node.(*ast.Ident); isName && name.Name == "os" && !allowed[name] {
			only = false
		}
		return only
	})
	return only
}

func fileDigest(path string) (string, error) {
	body, err := readFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}
