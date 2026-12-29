package challengerun

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/testresult"
)

var (
	scriptHook = lazyregexp.New(`\b(?:before|after)(?:All|Each)?\s*(?:<[^()\n]*>)?\s*\(`)
	// The group is a test of a runner. Other names can belong to a wrapper.
	scriptTest = lazyregexp.New(`\b(?:([fx]?(?:test|it)(?:\.(?:only|skip|each|for|fails|failing|concurrent|sequential|serial|todo|skipIf|runIf|todoIf|if))*)|[\w$]*[tT]est[\w$]*|it[A-Z][\w$]*)\s*(?:<[^()\n]*>)?\s*(?:` + "`[^`]*`" + `\s*)?\(`)
	// A table or a condition stands in a call of its own before the test.
	scriptChain   = lazyregexp.New(`^\s*(?:\.\w+\s*)*(?:` + "`[^`]*`" + `\s*)?\(`)
	scriptComment = lazyregexp.New(`^\s*(?://|/?\*)`)
	scriptTitle   = lazyregexp.New("^\\s*[\"'`]")
	scriptPlace   = lazyregexp.New(`(?m)(?:\(|\bat |❯ )([^()\n]+?\.[cm]?[jt]sx?):(\d+):(\d+)\)?$`)
	scriptFrame   = lazyregexp.New(`^\s*(?:at|❯) (?:async )?(?:new )?(?:[\w$#]+\.)*([\w$]+) (?:\[as [^\]]*\] )?\S`)
	scriptBody    = lazyregexp.New(`=>|\bfunction\b`)
	// A result that is only passed on leaves no place of the function around it.
	scriptPassing = lazyregexp.New(`=>\s*[^{\s]|\breturn\b`)
	scriptAssert  = lazyregexp.New(`\bexpect[.(]|\b[aA]ssert`)
	assertingHook = lazyregexp.New(`=>\s*(?:await\s+)?(?:expect|assert)\b`)
	// A definition ends with the bracket of its parameters or with an arrow.
	scriptFunction = lazyregexp.New(`([\w$]+)\s*[:=]\s*(?:async\b\s*)?(?:(?:function\b[\s*]*[\w$]*\s*)?(?:<[^()\n]*>)?\(|[\w$]+\s*=>)|([\w$]+)\s*(?:<[^()\n]*>)?\(`)
	// The type of the result can stand behind the parameters.
	scriptOpening = lazyregexp.New(`^\s*(?::[^{=;\n]*)?(?:=>\s*(\{)?|(\{))`)
	scriptName    = lazyregexp.New(`\.[cm]?[jt]sx?$`)
	testFile      = lazyregexp.New(`[._-](?:test|spec)\.[cm]?[jt]sx?$`)
)

type textPattern interface{ MatchString(string) bool }

// scriptCall is one call that registers a test or a hook. The arguments with
// the function begin at last.
type scriptCall struct {
	start, last, end int
	hook             bool
	// all is a hook around several tests. The others belong to each test.
	all bool
}

type scriptCalls struct {
	text  string
	calls []scriptCall
	// hooks is true for every sign of a hook. silent is true if one can fail
	// without a place of its own in the stack.
	hooks, silent bool
}

// scriptHooks returns the failures that come from the preparation or the cleanup
// around the tests, and those that cannot be told from one. Jest and Bun list
// such an error once for every test.
func (space *workspace) scriptHooks(report testresult.Report) []string {
	var hooks []string
	unclear := map[string][]string{}
	for _, id := range report.Failures() {
		item := report.Cases[id]
		file, _, _ := strings.Cut(id, "::")
		caller, known := item.Caller, true
		if caller == "" {
			caller, known = space.scriptCaller(file, item.Diagnostic)
		}
		if caller == testresult.CalledByHook {
			hooks = append(hooks, id)
		} else if !known {
			key := file + "\n" + item.Diagnostic
			unclear[key] = append(unclear[key], id)
		}
	}
	for _, same := range unclear {
		// Two tests seldom fail alike with no sign of a test in the stack.
		if len(same) > 1 {
			hooks = append(hooks, same...)
		}
	}
	return hooks
}

// scriptCaller finds the caller of the code that failed. It is not known when
// nothing in the stack or in the test file speaks for a test.
func (space *workspace) scriptCaller(file, diagnostic string) (caller testresult.Caller, known bool) {
	if space.inScriptHook(diagnostic) {
		return testresult.CalledByHook, true
	}
	caller, name, last := space.callerInStack(diagnostic)
	if caller != "" {
		return caller, true
	}
	own := space.scriptCalls(space.scriptFile(file))
	inHook := func(word textPattern) bool {
		return own.mention(word, true) || last != "" && space.scriptCalls(last).mention(word, true) || word.MatchString(space.sharedHooks())
	}
	switch {
	case name != "":
		// The runner calls a named function without a place in the test file. A
		// function that only passes on a result leaves no place either.
		word := regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`)
		switch {
		case inHook(word):
			return testresult.CalledByHook, true
		case own.passes(name):
			return testresult.CalledByTest, true
		case own.mention(word, false):
			return "", !own.silent
		case own.silent:
			return testresult.CalledByHook, true
		}
	case last != "":
		// A function without a name in the test file can belong to an unknown
		// wrapper of a test.
		if own.silent && last != space.scriptFile(file) {
			return testresult.CalledByHook, true
		}
	case scriptAssert.MatchString(diagnostic):
		// Bun has no stack for a test that is nothing but an assertion.
		if inHook(assertingHook) {
			return testresult.CalledByHook, true
		}
		return "", !own.silent
	case own.hooks:
		return testresult.CalledByHook, true
	}
	return "", false
}

// inScriptHook reports whether the stack itself shows a hook.
func (space *workspace) inScriptHook(diagnostic string) bool {
	caller, _, _ := space.callerInStack(diagnostic)
	return caller == testresult.CalledByHook || strings.Contains(diagnostic, " TestHook.run")
}

// callerInStack looks for the outermost place inside of a test or a hook. Without
// one it returns the name and the file of the outermost function. The source goes
// first: with a source map Jest names what the function calls.
func (space *workspace) callerInStack(diagnostic string) (caller testresult.Caller, name, last string) {
	for _, line := range slices.Backward(strings.Split(diagnostic, "\n")) {
		file, row, column := space.placeInProject(line)
		if file == "" {
			continue
		}
		calls := space.scriptCalls(file)
		at := calls.offset(row, column)
		if caller := calls.around(at); caller != "" {
			return caller, "", file
		}
		if last == "" {
			last = file
			name = functionAround(calls.text, at)
			if frame := scriptFrame.FindStringSubmatch(line); frame != nil && name == "" {
				name = frame[1]
			}
		}
	}
	return "", name, last
}

// beganInTest reports whether the outermost call on a stack that registers
// something belongs to one test. Without such a call nobody can tell.
func (space *workspace) beganInTest(stack string) bool {
	for _, line := range slices.Backward(strings.Split(stack, "\n")) {
		file, row, column := space.placeInProject(line)
		if file == "" {
			continue
		}
		calls := space.scriptCalls(file)
		if call, found := calls.innermost(calls.offset(row, column)); found {
			return !call.all
		}
	}
	return false
}

// placeInProject reads the place in a line of a stack. The file is empty if it
// does not belong to the project.
func (space *workspace) placeInProject(line string) (file string, row, column int) {
	match := scriptPlace.FindStringSubmatch(line)
	if match == nil || strings.HasPrefix(match[1], "node:") || strings.Contains(match[1], "node_modules/") {
		return "", 0, 0
	}
	row, rowErr := strconv.Atoi(match[2])
	column, columnErr := strconv.Atoi(match[3])
	if errors.Join(rowErr, columnErr) != nil {
		return "", 0, 0
	}
	return space.scriptFile(match[1]), row, column
}

// functionAround names the innermost function with a name that holds a place.
func functionAround(text string, at int) string {
	found := ""
	at = min(at, len(text))
	for _, match := range scriptFunction.FindAllStringSubmatchIndex(text[:at], -1) {
		name := ""
		for group := 2; group < len(match); group += 2 {
			if match[group] >= 0 {
				name = text[match[group]:match[group+1]]
			}
		}
		if slices.Contains([]string{"if", "for", "while", "switch", "catch", "with", "function"}, name) {
			continue
		}
		open := match[1]
		if text[open-1] == '(' {
			open = callEnd(text, open)
		} else {
			open -= len("=>")
		}
		opening := scriptOpening.FindStringSubmatchIndex(text[open:])
		if open == 0 || opening == nil || open+opening[1] > at {
			continue
		}
		body := open + opening[1]
		if opening[2] >= 0 || opening[4] >= 0 {
			if end := callEnd(text, body); end > 0 && end <= at {
				continue
			}
		} else if strings.Contains(text[body:at], ";") {
			continue
		}
		found = name
	}
	return found
}

func (space *workspace) scriptCalls(file string) scriptCalls {
	if known, ok := space.calls[file]; ok {
		return known
	}
	var found scriptCalls
	if body, err := boundedio.ReadRegularFile(file, maxSourceFile); err == nil {
		found = findScriptCalls(string(body))
	}
	if space.calls == nil {
		space.calls = map[string]scriptCalls{}
	}
	space.calls[file] = found
	return found
}

func findScriptCalls(text string) scriptCalls {
	found := scriptCalls{text: text}
	for _, match := range scriptHook.FindAllStringIndex(text, -1) {
		if scriptComment.MatchString(text[strings.LastIndexByte(text[:match[0]], '\n')+1 : match[0]]) {
			continue
		}
		found.hooks = true
		end := callEnd(text, match[1])
		if end > 0 {
			found.calls = append(found.calls, scriptCall{start: match[0], last: match[1], end: end, hook: true, all: !strings.Contains(text[match[0]:match[1]], "Each")})
		}
		body := text[match[1]:max(match[1], end)]
		found.silent = found.silent || !scriptBody.MatchString(body) || scriptPassing.MatchString(body)
	}
	for _, match := range scriptTest.FindAllStringSubmatchIndex(text, -1) {
		call := scriptCall{start: match[0], last: match[1], end: callEnd(text, match[1])}
		if match[2] < 0 || match[0] > 0 && text[match[0]-1] == '.' {
			// Only a title tells t.test and a wrapper from another function.
			if !scriptTitle.MatchString(text[match[1]:]) {
				continue
			}
			call.start = call.last
		}
		for call.end > 0 {
			next := scriptChain.FindStringSubmatchIndex(text[call.end:])
			if next == nil {
				break
			}
			call.last = call.end + next[1]
			call.end = callEnd(text, call.last)
		}
		// A wrapper with a hook inside is a group of tests.
		group := match[2] < 0 && call.end > 0 && scriptHook.MatchString(text[call.last:call.end])
		if call.end > 0 && !group {
			found.calls = append(found.calls, call)
		}
	}
	return found
}

func (c scriptCalls) offset(row, column int) int {
	at := 0
	for range row - 1 {
		_, rest, found := strings.Cut(c.text[at:], "\n")
		if !found {
			break
		}
		at = len(c.text) - len(rest)
	}
	return at + column - 1
}

// around says what the innermost call at a place registers.
func (c scriptCalls) around(at int) testresult.Caller {
	call, found := c.innermost(at)
	switch {
	case !found:
		return ""
	case call.hook:
		return testresult.CalledByHook
	}
	return testresult.CalledByTest
}

func (c scriptCalls) innermost(at int) (inner scriptCall, found bool) {
	for _, call := range c.calls {
		if call.start <= at && at < call.end && (!found || call.start > inner.start) {
			inner, found = call, true
		}
	}
	return inner, found
}

func (c scriptCalls) mention(word textPattern, hook bool) bool {
	return slices.ContainsFunc(c.calls, func(call scriptCall) bool {
		return call.hook == hook && word.MatchString(c.text[call.start:call.end])
	})
}

// passes reports whether a test gets the function itself.
func (c scriptCalls) passes(name string) bool {
	argument := regexp.MustCompile(`,\s*(?:[\w$]+\.)*` + regexp.QuoteMeta(name) + `\s*(?:as\b[^,)]*)?[,)]`)
	return slices.ContainsFunc(c.calls, func(call scriptCall) bool {
		arguments := c.text[call.last:call.end]
		if body := scriptBody.FindStringSubmatchIndex(arguments); body != nil {
			arguments = arguments[:body[0]]
		}
		return !call.hook && argument.MatchString(arguments)
	})
}

// sharedHooks is the text of all hooks outside of test files. A setup file does
// not appear in the stack of a function that it passes on.
func (space *workspace) sharedHooks() string {
	if space.shared != nil {
		return *space.shared
	}
	var all strings.Builder
	_ = filepath.WalkDir(space.directory, func(name string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return nil
		case entry.IsDir() && (entry.Name() == "node_modules" || entry.Name() == ".git"):
			return filepath.SkipDir
		case entry.Type().IsRegular() && scriptName.MatchString(name) && !testFile.MatchString(name):
			body, err := boundedio.ReadRegularFile(name, maxSourceFile)
			if err != nil {
				return nil
			}
			text := string(body)
			for _, match := range scriptHook.FindAllStringIndex(text, -1) {
				all.WriteString(text[match[0]:max(match[1], callEnd(text, match[1]))] + "\n")
			}
		}
		return nil
	})
	text := all.String()
	space.shared = &text
	return text
}

// callEnd is the place behind the bracket that closes a call, or 0. Brackets in
// strings, patterns and comments do not count.
func callEnd(text string, at int) int {
	depth := 1
	// templates holds the depth at each open ${ of a template string.
	var templates []int
	template := func(from int) int {
		for ; from < len(text); from++ {
			switch {
			case text[from] == '\\':
				from++
			case text[from] == '`':
				return from
			case strings.HasPrefix(text[from:], "${"):
				templates = append(templates, depth)
				depth++
				return from + 1
			}
		}
		return from
	}
	for ; at < len(text); at++ {
		switch text[at] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
			if depth == 0 {
				return at + 1
			}
			if last := len(templates) - 1; last >= 0 && text[at] == '}' && templates[last] == depth {
				templates = templates[:last]
				at = template(at + 1)
			}
		case '`':
			at = template(at + 1)
		case '"', '\'':
			quote := text[at]
			for at++; at < len(text) && text[at] != quote && text[at] != '\n'; at++ {
				if text[at] == '\\' {
					at++
				}
			}
		case '/':
			end := ""
			if strings.HasPrefix(text[at:], "//") {
				end = "\n"
			} else if strings.HasPrefix(text[at:], "/*") {
				end = "*/"
			} else {
				before := strings.TrimRight(text[max(0, at-20):at], " \t")
				if before == "" || strings.ContainsAny(before[len(before)-1:], "(,=:[!&|?{;\n") || strings.HasSuffix(before, "return") {
					at = patternEnd(text, at)
				}
				continue
			}
			skip := strings.Index(text[at+2:], end)
			if skip < 0 {
				return 0
			}
			at += 1 + skip + len(end)
		}
	}
	return 0
}

// patternEnd is the slash that closes a regular expression, or the start again
// when the line has none.
func patternEnd(text string, at int) int {
	class := false
	for end := at + 1; end < len(text) && text[end] != '\n'; end++ {
		switch text[end] {
		case '\\':
			end++
		case '[':
			class = true
		case ']':
			class = false
		case '/':
			if !class {
				return end
			}
		}
	}
	return at
}

// scriptFile finds the file that a runner names. The name can be relative to a
// package below, and words can stand before it. "" means that there is none.
func (space *workspace) scriptFile(reported string) string {
	if known, ok := space.found[reported]; ok {
		return known
	}
	found := space.findScript(strings.TrimPrefix(reported, "file://"))
	if space.found == nil {
		space.found = map[string]string{}
	}
	space.found[reported] = found
	return found
}

func (space *workspace) findScript(reported string) string {
	regular := func(name string) bool {
		info, err := os.Stat(name)
		return err == nil && info.Mode().IsRegular()
	}
	for {
		full := filepath.FromSlash(reported)
		if !filepath.IsAbs(full) {
			full = filepath.Join(space.directory, full)
		}
		if regular(full) {
			return full
		}
		if found := space.fileBelow(reported); found != "" {
			return found
		}
		_, rest, more := strings.Cut(reported, " ")
		if !more {
			return ""
		}
		reported = rest
	}
}

func (space *workspace) fileBelow(reported string) string {
	found := ""
	_ = filepath.WalkDir(space.directory, func(name string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return nil
		case entry.IsDir() && (entry.Name() == "node_modules" || entry.Name() == ".git"):
			return filepath.SkipDir
		case entry.Type().IsRegular() && entry.Name() == path.Base(reported) && namesFile(reported, filepath.ToSlash(name)):
			found = name
			return filepath.SkipAll
		}
		return nil
	})
	return found
}
