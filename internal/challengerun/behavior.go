package challengerun

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/shellcommand"
	"reconc.dev/reconc/internal/testresult"
)

// maxBehaviorRounds bounds the builds that look for old bodies that do not fit
// the new code.
const maxBehaviorRounds = 4

var (
	//go:embed behavior.py
	pythonBehavior string
	//go:embed behavior.cjs
	scriptBehavior string
)

// versionPair is a changed text file with both versions.
type versionPair struct {
	path           string
	old, new       []byte
	hasOld, hasNew bool
}

// reshaped is the new code of one language with the old behavior.
type reshaped struct {
	files             map[string][]byte
	restored, emptied []challenge.Function
	// names is true when tests can need something that the old code lacks.
	names bool
	// covered are the lines of functions that were taken back, inert those that
	// no test can notice alone, such as imports.
	covered, oldCovered, inert, oldInert map[string][]lineRange
	// tests are the changed tests by file.
	tests      map[string][]string
	unmeasured []string
}

func newReshaped() reshaped {
	return reshaped{files: map[string][]byte{}, covered: map[string][]lineRange{}, oldCovered: map[string][]lineRange{},
		inert: map[string][]lineRange{}, oldInert: map[string][]lineRange{}, tests: map[string][]string{}}
}

func (result *reshaped) add(other reshaped) {
	for name, body := range other.files {
		result.files[name] = body
	}
	result.restored, result.emptied = append(result.restored, other.restored...), append(result.emptied, other.emptied...)
	result.names = result.names || other.names
	for _, pair := range []struct{ to, from map[string][]lineRange }{{result.covered, other.covered}, {result.oldCovered, other.oldCovered},
		{result.inert, other.inert}, {result.oldInert, other.oldInert}} {
		for name, ranges := range pair.from {
			pair.to[name] = append(pair.to[name], ranges...)
		}
	}
	for name, tests := range other.tests {
		result.tests[name] = tests
	}
}

// language says how to take back the behavior of a file.
func language(name string) string {
	switch path.Ext(name) {
	case ".go":
		return "go"
	case ".py":
		return "python"
	case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
		return "script"
	}
	return ""
}

// pairs reads both versions of the changed files of one language.
func (versions *versions) pairs(wanted string) ([]versionPair, error) {
	var found []versionPair
	for _, name := range versions.paths {
		if language(name) != wanted || strings.HasSuffix(name, ".d.ts") {
			continue
		}
		pair := versionPair{path: name}
		usable := true
		for _, side := range []struct {
			version string
			body    *[]byte
			present *bool
		}{{"old", &pair.old, &pair.hasOld}, {"new", &pair.new, &pair.hasNew}} {
			if versions.missing(side.version, name) {
				continue
			}
			info, err := os.Lstat(versions.stored(side.version, name))
			if err != nil {
				return nil, err
			}
			body, present, err := versions.read(side.version, name)
			if err != nil {
				return nil, err
			}
			usable = usable && info.Mode().IsRegular() && isText(body)
			*side.body, *side.present = body, present
		}
		if usable {
			found = append(found, pair)
		}
	}
	return found, nil
}

// OldBehavior prepares the new code with the old behavior.
func (space *workspace) OldBehavior(ctx context.Context, noBuild bool) (*challenge.OldBehavior, error) {
	goFiles, err := space.code.pairs("go")
	if err != nil {
		return nil, err
	}
	pythonFiles, err := space.code.pairs("python")
	if err != nil {
		return nil, err
	}
	scriptFiles, err := space.code.pairs("script")
	if err != nil {
		return nil, err
	}
	if !noBuild && len(pythonFiles) == 0 && (len(scriptFiles) == 0 || space.checksTypes(scriptFiles)) {
		// A compiler looked for every name before the tests failed.
		return nil, nil
	}
	behavior := &challenge.OldBehavior{Restored: []challenge.Function{}, Emptied: []challenge.Function{}}
	if len(goFiles)+len(pythonFiles)+len(scriptFiles) == 0 {
		behavior.State = challenge.BehaviorUnsupported
		return behavior, nil
	}
	others := newReshaped()
	for _, one := range []struct {
		files []versionPair
		run   func(context.Context, []versionPair) (reshaped, bool, error)
	}{{pythonFiles, space.reshapePython}, {scriptFiles, space.reshapeScript}} {
		if len(one.files) == 0 {
			continue
		}
		result, usable, err := one.run(ctx, one.files)
		if err != nil {
			return nil, err
		}
		if !usable {
			behavior.State = challenge.BehaviorUnsupported
			return behavior, nil
		}
		others.add(result)
	}
	dropped := map[string]bool{}
	for round := 0; ; round++ {
		shape := newReshaped()
		shape.add(others)
		if len(goFiles) > 0 {
			result, err := goBehavior(goFiles, dropped)
			if err != nil {
				// The file does not parse, so the build check failed as well.
				behavior.State = challenge.BehaviorUnsupported
				return behavior, nil
			}
			shape.add(result)
		}
		if len(shape.restored)+len(shape.emptied) == 0 {
			return nil, nil
		}
		behavior.Restored, behavior.Emptied = bounded(shape.restored), bounded(shape.emptied)
		behavior.Outside = space.outside(shape)
		if !noBuild && !shape.names && behavior.Outside == nil {
			// The old code has every name, so this state is the old code.
			return nil, nil
		}
		space.code.reshape(shape.files)
		if space.labels, err = space.changedTests(ctx); err != nil {
			return nil, err
		}
		built, known, err := space.Builds(ctx, challenge.Arrangement{Code: challenge.Behavior})
		if err != nil {
			return nil, err
		}
		if built || !known || ctx.Err() != nil {
			return behavior, nil
		}
		found := false
		if round < maxBehaviorRounds && len(goFiles) > 0 {
			if found, err = space.dropBroken(ctx, shape, dropped); err != nil {
				return nil, err
			}
		}
		if !found {
			behavior.State = challenge.BehaviorNoBuild
			return behavior, nil
		}
	}
}

func bounded(functions []challenge.Function) []challenge.Function {
	return append([]challenge.Function{}, functions[:min(len(functions), challenge.MaxNames)]...)
}

// checksTypes reports whether a passing build check proves that every name of
// the files exists. Plain JavaScript has no such check.
func (space *workspace) checksTypes(files []versionPair) bool {
	typed := slices.ContainsFunc(space.checks, func(check buildCheck) bool { return strings.Contains(check.command, "tsc") })
	return typed && space.checksPass != nil && *space.checksPass &&
		!slices.ContainsFunc(files, func(pair versionPair) bool { return !strings.Contains(path.Ext(pair.path), "ts") })
}

// outside returns the parts of the change that the old behavior does not take
// back, or nil if there are none.
func (space *workspace) outside(shape reshaped) *challenge.Detail {
	detail := &challenge.Detail{Parts: []challenge.Part{}}
	for _, part := range space.lines.parts {
		if lines := space.code.uncovered(part, shape); lines > 0 {
			part.Lines = lines
			detail.Parts = append(detail.Parts, part)
			detail.CodeLines += lines
		}
	}
	if len(detail.Parts) == 0 {
		return nil
	}
	return detail
}

// uncovered counts the lines of a part outside of the functions that were taken
// back. Blank lines, comments and imports do not count.
func (versions *versions) uncovered(part challenge.Part, shape reshaped) int {
	count := func(version string, from, to int, ranges ...[]lineRange) int {
		body, _, err := versions.read(version, part.Path)
		if err != nil {
			return to - from + 1
		}
		lines := 0
		for line := from; line <= to; line++ {
			inside := slices.ContainsFunc(slices.Concat(ranges...), func(one lineRange) bool { return line >= one.from && line <= one.to })
			if !inside && countNoise(part.Path, body, line-1, 1) == 0 {
				lines++
			}
		}
		return lines
	}
	added := count("new", part.Start, part.End, shape.covered[part.Path], shape.inert[part.Path])
	removed := count("old", part.OldStart, part.OldEnd, shape.oldCovered[part.Path], shape.oldInert[part.Path])
	if part.Kind == challenge.PartFile && part.End >= part.Start && language(part.Path) == "" {
		return part.Lines
	}
	return max(added, removed)
}

var goDiagnostic = lazyregexp.New(`(?m)^(?:vet: )?(?:\./)?([^\s:][^:\n]*\.go):(\d+):(?:\d+:)? `)

// dropBroken finds the old bodies that the compiler rejects.
func (space *workspace) dropBroken(ctx context.Context, shape reshaped, dropped map[string]bool) (bool, error) {
	places, err := space.goErrors(ctx)
	if err != nil {
		return false, err
	}
	found := false
	for _, place := range places {
		name := closestPath(shape.files, place.file)
		if name == "" {
			continue
		}
		key := name + " " + goDeclarationAt(name, shape.files[name], place.line)
		if !strings.HasSuffix(key, " ") && !dropped[key] {
			dropped[key], found = true, true
		}
	}
	return found, nil
}

type goErrorPlace struct {
	file string
	line int
}

// goErrors lists the places that the compiler rejects in the present copy.
func (space *workspace) goErrors(ctx context.Context) ([]goErrorPlace, error) {
	var places []goErrorPlace
	for _, check := range space.checks {
		text, isGo := strings.CutPrefix(check.command, "go vet "+shellcommand.GoTypeCheck)
		before := ""
		if !isGo {
			if before, text, isGo = strings.Cut(check.command, "go vet "+shellcommand.GoTypeCheck); !isGo {
				continue
			}
		}
		// The compiler lists all errors of a package, the vet tool only one.
		result, err := space.execute(ctx, before+"go build -gcflags=-e -o "+os.DevNull+text)
		if err != nil {
			return nil, err
		}
		for _, match := range goDiagnostic.FindAllStringSubmatch(result.output, -1) {
			line, err := strconv.Atoi(match[2])
			if err != nil {
				continue
			}
			places = append(places, goErrorPlace{file: filepath.ToSlash(match[1]), line: line})
		}
	}
	return places, nil
}

// closestPath finds the changed file that a tool names relative to its own
// directory.
func closestPath(files map[string][]byte, named string) string {
	for strings.HasPrefix(named, "../") {
		named = named[len("../"):]
	}
	best := ""
	for name := range files {
		if (name == named || strings.HasSuffix(name, "/"+named) || strings.HasSuffix(named, "/"+name)) && (best == "" || len(name) < len(best)) {
			best = name
		}
	}
	return best
}

// changedTests lists the changed tests of the languages whose runners can name
// what they executed.
func (space *workspace) changedTests(ctx context.Context) (map[string][]string, error) {
	if space.labels != nil {
		return space.labels, nil
	}
	tests := map[string][]string{}
	goFiles, err := space.tests.pairs("go")
	if err != nil {
		return nil, err
	}
	for _, pair := range goFiles {
		if changed := changedGoTests(pair); len(changed) > 0 {
			tests[pair.path] = changed
		}
	}
	pythonFiles, err := space.tests.pairs("python")
	if err != nil || len(pythonFiles) == 0 {
		return tests, err
	}
	result, usable, err := space.reshapePython(ctx, pythonFiles)
	if err != nil || !usable {
		return tests, err
	}
	for name, changed := range result.tests {
		tests[name] = changed
	}
	return tests, nil
}

// helperFile is one file of a request to a language helper.
type helperFile struct {
	Path string  `json:"path"`
	Old  *string `json:"old"`
	New  *string `json:"new"`
}

type helperAnswer struct {
	Error      string              `json:"error"`
	Files      map[string]string   `json:"files"`
	Restored   [][2]string         `json:"restored"`
	Emptied    [][2]string         `json:"emptied"`
	Names      bool                `json:"names"`
	Covered    map[string][][2]int `json:"covered"`
	OldCovered map[string][][2]int `json:"old_covered"`
	Inert      map[string][][2]int `json:"inert"`
	OldInert   map[string][][2]int `json:"old_inert"`
	Tests      map[string][]string `json:"tests"`
	Unmeasured []string            `json:"unmeasured"`
}

// helper runs a script of Reconc with the interpreter of the project. usable is
// false when the interpreter or its parser is missing or rejects a file.
func (space *workspace) helper(ctx context.Context, interpreter, name, script string, files []versionPair) (reshaped, bool, error) {
	result := newReshaped()
	request := make([]helperFile, 0, len(files))
	for _, pair := range files {
		one := helperFile{Path: pair.path}
		if old := string(pair.old); pair.hasOld {
			one.Old = &old
		}
		if fresh := string(pair.new); pair.hasNew {
			one.New = &fresh
		}
		request = append(request, one)
	}
	directory, err := os.MkdirTemp(space.home, "behavior-")
	if err != nil {
		return result, false, err
	}
	defer func() { _ = os.RemoveAll(directory) }()
	body, err := json.Marshal(request)
	if err != nil {
		return result, false, err
	}
	program, question, answer := filepath.Join(directory, name), filepath.Join(directory, "question.json"), filepath.Join(directory, "answer.json")
	if err := errors.Join(os.WriteFile(program, []byte(script), 0o600), os.WriteFile(question, body, 0o600)); err != nil {
		return result, false, err
	}
	run, err := space.execute(ctx, strings.Join([]string{interpreter, quoteArgument(program), quoteArgument(question), quoteArgument(answer)}, " "))
	if err != nil || run.exitCode != 0 || run.timedOut {
		return result, false, err
	}
	body, err = boundedio.ReadRegularFile(answer, maxGitOutput)
	if err != nil {
		return result, false, nil
	}
	var reply helperAnswer
	if err := json.Unmarshal(body, &reply); err != nil {
		return result, false, fmt.Errorf("read the answer of %s: %w", name, err)
	}
	if reply.Error != "" {
		return result, false, nil
	}
	for path, text := range reply.Files {
		result.files[path] = []byte(text)
	}
	for _, one := range reply.Restored {
		result.restored = append(result.restored, challenge.Function{Path: one[0], Name: one[1]})
	}
	for _, one := range reply.Emptied {
		result.emptied = append(result.emptied, challenge.Function{Path: one[0], Name: one[1]})
	}
	for _, pair := range []struct {
		to   map[string][]lineRange
		from map[string][][2]int
	}{{result.covered, reply.Covered}, {result.oldCovered, reply.OldCovered}, {result.inert, reply.Inert}, {result.oldInert, reply.OldInert}} {
		for path, ranges := range pair.from {
			for _, one := range ranges {
				pair.to[path] = append(pair.to[path], lineRange{from: one[0], to: one[1]})
			}
		}
	}
	result.names, result.tests = reply.Names, reply.Tests
	result.unmeasured = reply.Unmeasured
	return result, true, nil
}

var pythonWord = lazyregexp.New(`^(.*/)?python[0-9.]*$`)

// pythonInterpreter finds the interpreter behind a test command.
func (space *workspace) pythonInterpreter() string {
	words := strings.Fields(space.command)
	for index, word := range words {
		word = strings.Trim(word, `"'`)
		if pythonWord.MatchString(word) {
			return strings.Join(words[:index+1], " ")
		}
		if base := path.Base(word); base == "pytest" || base == "py.test" {
			if index > 0 && words[index-1] == "run" {
				// uv run pytest, poetry run pytest and others.
				return strings.Join(words[:index], " ") + " python"
			}
			before := strings.Join(words[:index], " ")
			if strings.Contains(word, "/") {
				return strings.TrimSpace(before + " " + path.Dir(word) + "/python")
			}
			break
		}
	}
	return "python3"
}

func (space *workspace) reshapePython(ctx context.Context, files []versionPair) (reshaped, bool, error) {
	return space.helper(ctx, space.pythonInterpreter()+" -I", "behavior.py", pythonBehavior, files)
}

func (space *workspace) reshapeScript(ctx context.Context, files []versionPair) (reshaped, bool, error) {
	// The parser is the one of the project, looked up from the changed file.
	from := filepath.Join(space.directory, filepath.FromSlash(path.Dir(files[0].path)))
	return space.helper(ctx, "RECONC_RESOLVE_FROM="+quoteArgument(from)+" node", "behavior.cjs", scriptBehavior, files)
}

var (
	goTestLine    = lazyregexp.New(`^--- (PASS|FAIL|SKIP): (\S+) \(`)
	goPackageLine = lazyregexp.New(`^(?:ok|FAIL)\s+(\S+)\s`)
	pytestLine    = lazyregexp.New(`^(PASSED|FAILED) (\S+?\.py)::(.+)$`)
)

// labelEnvironment makes go test and pytest name every test they execute.
// Other runners ignore the variables.
func labelEnvironment(environment []string) []string {
	return extend(extend(environment, "GOFLAGS", "-v"), "PYTEST_ADDOPTS", "-rpfE")
}

func extend(environment []string, name, value string) []string {
	result := slices.Clone(environment)
	for index, entry := range result {
		if before, found := strings.CutPrefix(entry, name+"="); found {
			result[index] = name + "=" + strings.TrimSpace(before+" "+value)
			return result
		}
	}
	return append(result, name+"="+value)
}

// label reads which of the changed tests passed and failed. A test that the
// output does not name gets no label.
func (space *workspace) label(output string) []challenge.TestLabel {
	failed := map[string]bool{}
	ran := map[string]bool{}
	note := func(file, name string, fail bool) {
		key := file + "\x00" + name
		ran[key], failed[key] = true, failed[key] || fail
	}
	pending := map[string]string{}
	for line := range strings.Lines(output) {
		line = strings.TrimRight(line, "\r\n")
		if match := goTestLine.FindStringSubmatch(line); match != nil {
			pending[match[2]] = match[1]
		} else if match := goPackageLine.FindStringSubmatch(line); match != nil {
			for file, tests := range space.labels {
				if path.Ext(file) != ".go" || !space.inPackage(file, match[1]) {
					continue
				}
				for _, name := range tests {
					if outcome := pending[name]; outcome == "PASS" || outcome == "FAIL" {
						note(file, name, outcome == "FAIL")
					}
				}
			}
			pending = map[string]string{}
		} else if match := pytestLine.FindStringSubmatch(line); match != nil {
			id, _ := testresult.PytestSummary(match[3])
			name, _, _ := strings.Cut(id, "[")
			for file, tests := range space.labels {
				if (file == match[2] || strings.HasSuffix(file, "/"+match[2])) && slices.Contains(tests, name) {
					note(file, id, match[1] != "PASSED")
				}
			}
		}
	}
	var labels []challenge.TestLabel
	for _, file := range space.tests.paths {
		var observed []string
		for key := range ran {
			if name, ok := strings.CutPrefix(key, file+"\x00"); ok {
				observed = append(observed, name)
			}
		}
		slices.Sort(observed)
		for _, name := range observed {
			key := file + "\x00" + name
			if !ran[key] || len(labels) == challenge.MaxNames {
				continue
			}
			shows := challenge.ShowsOld
			if failed[key] {
				shows = challenge.ShowsNew
			}
			labels = append(labels, challenge.TestLabel{Path: file, Name: name, Shows: shows})
		}
	}
	return labels
}

// inPackage reports whether a file belongs to the package of an import path.
func (space *workspace) inPackage(file, importPath string) bool {
	module, found := nearest(space.directory, file, "go.mod")
	if !found {
		return false
	}
	body, err := boundedio.ReadRegularFile(filepath.Join(space.directory, filepath.FromSlash(module), "go.mod"), maxSourceFile)
	if err != nil {
		return false
	}
	for line := range strings.Lines(string(body)) {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "module" {
			below, err := filepath.Rel(filepath.FromSlash(module), filepath.FromSlash(path.Dir(file)))
			return err == nil && path.Join(strings.Trim(fields[1], `"`), filepath.ToSlash(below)) == importPath
		}
	}
	return false
}
