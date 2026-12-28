package challengerun

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/lazyregexp"
)

var (
	scriptHook  = lazyregexp.New(`\b(?:before|after)(?:All|Each)?\s*\(`)
	scriptPlace = lazyregexp.New(`(?m)(?:\(|\bat |❯ )([^()\n]+?\.[cm]?[jt]sx?):(\d+):(\d+)\)?$`)
)

// inScriptHook reports whether a failure comes from the preparation or the
// cleanup around the tests. Jest lists such an error once for every test.
func (space *workspace) inScriptHook(diagnostic string) bool {
	if strings.Contains(diagnostic, " TestHook.run") {
		return true
	}
	for _, match := range scriptPlace.FindAllStringSubmatch(diagnostic, -1) {
		if strings.HasPrefix(match[1], "node:") || strings.Contains(match[1], "node_modules/") {
			continue
		}
		name := space.scriptFile(match[1])
		if name == "" {
			continue
		}
		body, err := boundedio.ReadRegularFile(name, maxSourceFile)
		line, lineErr := strconv.Atoi(match[2])
		column, columnErr := strconv.Atoi(match[3])
		if errors.Join(err, lineErr, columnErr) != nil {
			continue
		}
		text := string(body)
		at := 0
		for range line - 1 {
			_, rest, found := strings.Cut(text[at:], "\n")
			if !found {
				break
			}
			at = len(text) - len(rest)
		}
		at += column - 1
		for _, hook := range scriptHook.FindAllStringIndex(text, -1) {
			if hook[0] <= at && at < callEnd(text, hook[1]) {
				return true
			}
		}
	}
	return false
}

// callEnd is the place behind the bracket that closes a call, or 0. Brackets in
// strings and comments do not count.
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
