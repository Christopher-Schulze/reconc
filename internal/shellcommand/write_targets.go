package shellcommand

import (
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// WriteTargets lists the files a Bash command writes through literal
// targets: output redirections, `tee`, `cp`/`mv`/`install`/`ln`
// destinations (and `mv` sources, which disappear), `touch`, `truncate`,
// `rm`, and `sed -i` operands and the like, also inside nested shell bodies and
// commands that another program such as `find -exec` starts. Complete is
// false when a target of a known writer is not a literal or the command
// cannot be analyzed; callers keep enforcing those writes after execution.
// DirectoryEntries lists the writes that only happen when a destination turns
// out to be a directory, which the caller decides from the filesystem.
// ChangesDirectory reports a `cd`, `pushd` or `popd`, after which a relative
// target no longer names a path relative to the starting directory.
//
// Patterns are targets with unquoted `*`, `?`, or `[...]`, which name every file
// that matches.
type WriteTargets struct {
	Paths            []string
	Patterns         []string
	DirectoryEntries []DirectoryEntry
	Complete         bool
	ChangesDirectory bool
}

// DirectoryEntry is the write `cp source destination` makes inside destination
// when destination is a directory.
type DirectoryEntry struct {
	Directory string
	Path      string
}

// LiteralWriteTargets analyzes command within the nesting budget.
func LiteralWriteTargets(command string, maxDepth int) WriteTargets {
	targets := WriteTargets{Complete: true}
	if len(command) > maxCommandBytes || maxDepth < 0 {
		targets.Complete = false
		return targets
	}
	state := newParserState()
	collectWriteTargets(&state, command, maxDepth, &targets)
	targets.Paths = dedupeStrings(targets.Paths)
	targets.Patterns = dedupeStrings(targets.Patterns)
	targets.DirectoryEntries = dedupeDirectoryEntries(targets.DirectoryEntries)
	return targets
}

func collectWriteTargets(state *parserState, command string, depth int, targets *WriteTargets) {
	if depth < 0 {
		targets.Complete = false
		return
	}
	file, err := state.parse(command, "write-targets")
	if err != nil {
		targets.Complete = false
		return
	}
	known := literalVariables(file)
	bodies := shellInput(file)
	collect := func(words []commandWord, input string, starts bool) [][]commandWord {
		effective, _, resolved := effectiveWords(words)
		if !resolved || len(effective) == 0 || effective[0].dynamic {
			return nil
		}
		collectWriterOperands(effective, targets)
		if nested, ok := nestedCommandString(effective); !ok {
			targets.Complete = false
		} else if nested != "" {
			collectWriteTargets(state, nested, depth-1, targets)
		} else if input != "" && readsShellInput(effective) {
			collectWriteTargets(state, input, depth-1, targets)
		}
		if !starts {
			return nil
		}
		launched, complete := launcherCommands(effective)
		targets.Complete = targets.Complete && complete
		return launched
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		switch typed := node.(type) {
		case *syntax.Redirect:
			collectRedirectTarget(typed, known.at(typed).values, targets)
		case *syntax.CallExpr:
			if len(typed.Args) > 0 {
				for _, launched := range collect(commandWords(typed.Args, known.at(typed)), bodies[typed], true) {
					collect(launched, "", false)
				}
			}
		}
		return true
	})
}

func collectRedirectTarget(redirect *syntax.Redirect, values map[string]string, targets *WriteTargets) {
	if !redirectWritesFile(redirect) {
		return
	}
	target, static := "", false
	if redirect.Word != nil {
		target, static = staticWordPartsIn(redirect.Word.Parts, false, values)
	}
	if !static || target == "" {
		targets.Complete = false
		return
	}
	targets.Paths = append(targets.Paths, target)
}

func collectWriterOperands(words []commandWord, targets *WriteTargets) {
	switch baseName(words[0].value) {
	case "cd", "pushd", "popd":
		targets.ChangesDirectory = true
	case "tee", "touch", "truncate", "rm", "rmdir", "unlink", "shred":
		addOperands(operandWords(words[1:]), targets)
	case "dd":
		for _, word := range words[1:] {
			if target, isOutput := strings.CutPrefix(word.value, "of="); isOutput {
				addOperands([]commandWord{{value: target, dynamic: word.dynamic}}, targets)
			}
		}
	case "git":
		collectGitTargets(words, targets)
	case "cp", "install", "ln":
		addDestinations(words[1:], targets)
	case "mv":
		operands := addDestinations(words[1:], targets)
		addOperands(operands, targets)
	case "sed":
		collectSedInPlaceFiles(words[1:], targets)
	}
}

// operandWords drops options; after `--` every word is an operand.
func operandWords(words []commandWord) []commandWord {
	operands := []commandWord{}
	for index, word := range words {
		if !word.dynamic && word.value == "--" {
			return append(operands, words[index+1:]...)
		}
		if word.dynamic || !strings.HasPrefix(word.value, "-") || word.value == "-" {
			operands = append(operands, word)
		}
	}
	return operands
}

func addOperands(operands []commandWord, targets *WriteTargets) {
	for _, operand := range operands {
		if operand.dynamic {
			targets.Complete = false
			continue
		}
		switch {
		case operand.value == "-" || operand.value == "/dev/null":
		case operand.value == "{}":
			// find and xargs put unknown names here.
			targets.Complete = false
		case operand.glob:
			targets.Patterns = append(targets.Patterns, operand.value)
		default:
			targets.Paths = append(targets.Paths, operand.value)
		}
	}
}

// collectGitTargets records what `git rm` and `git mv` do in the worktree.
func collectGitTargets(words []commandWord, targets *WriteTargets) {
	if len(words) < 3 || words[1].dynamic || words[2].dynamic {
		return
	}
	switch words[1].value {
	case "rm":
		if !slices.ContainsFunc(words, func(word commandWord) bool { return word.value == "--cached" }) {
			addOperands(operandWords(words[2:]), targets)
		}
	case "mv":
		addOperands(addDestinations(words[2:], targets), targets)
	}
}

// addDestinations records the destination of a copy-like command: the
// `-t`/`--target-directory` directory joined with each source name, or the
// last operand itself plus a directory entry for each source name, since the
// parser does not know whether that operand is a directory. It returns the
// source operands.
func addDestinations(words []commandWord, targets *WriteTargets) []commandWord {
	directory, hasDirectory := "", false
	filtered := make([]commandWord, 0, len(words))
	for index := 0; index < len(words); index++ {
		word := words[index]
		switch {
		case !word.dynamic && (word.value == "--target-directory" || targetDirectoryCluster(word.value)):
			if index+1 >= len(words) || words[index+1].dynamic {
				targets.Complete = false
				return nil
			}
			directory, hasDirectory = words[index+1].value, true
			index++
		case !word.dynamic && strings.HasPrefix(word.value, "--target-directory="):
			directory, hasDirectory = strings.TrimPrefix(word.value, "--target-directory="), true
		case !word.dynamic && slices.Contains([]string{"-S", "-m", "-g", "-o"}, word.value):
			index++
		case !word.dynamic && strings.HasPrefix(word.value, "-t") && len(word.value) > 2 && !strings.HasPrefix(word.value, "--"):
			directory, hasDirectory = word.value[2:], true
		default:
			filtered = append(filtered, word)
		}
	}
	operands := operandWords(filtered)
	if !hasDirectory {
		if len(operands) < 2 {
			return operands
		}
		destination := operands[len(operands)-1]
		operands = operands[:len(operands)-1]
		if destination.dynamic {
			targets.Complete = false
			return operands
		}
		directory = destination.value
		targets.Paths = append(targets.Paths, directory)
	}
	for _, source := range operands {
		if source.dynamic || source.glob || source.value == "{}" {
			targets.Complete = false
			continue
		}
		entry := strings.TrimSuffix(directory, "/") + "/" + baseName(strings.TrimSuffix(source.value, "/"))
		if hasDirectory {
			targets.Paths = append(targets.Paths, entry)
		} else {
			targets.DirectoryEntries = append(targets.DirectoryEntries, DirectoryEntry{Directory: directory, Path: entry})
		}
	}
	return operands
}

// targetDirectoryCluster reports short options such as `-rt` whose last one
// takes the target directory from the next word.
func targetDirectoryCluster(word string) bool {
	return len(word) > 1 && word[0] == '-' && word[1] != '-' && strings.HasSuffix(word, "t") && !strings.ContainsAny(word[1:len(word)-1], "Smgot")
}

// collectSedInPlaceFiles records the files `sed -i` rewrites: every operand
// after the script, or every operand when -e/-f supplies the script.
func collectSedInPlaceFiles(words []commandWord, targets *WriteTargets) {
	inPlace, scriptGiven := false, false
	operands := []commandWord{}
	for index := 0; index < len(words); index++ {
		word := words[index]
		switch {
		case word.dynamic || !strings.HasPrefix(word.value, "-") || word.value == "-":
			operands = append(operands, word)
		case word.value == "--":
			operands = append(operands, words[index+1:]...)
			index = len(words)
		case strings.HasPrefix(word.value, "--in-place"):
			inPlace = true
		case word.value == "--expression" || word.value == "--file":
			scriptGiven = true
			index++
		case strings.HasPrefix(word.value, "--expression=") || strings.HasPrefix(word.value, "--file="):
			scriptGiven = true
		case word.value == "--line-length":
			index++
		case !strings.HasPrefix(word.value, "--"):
			edits, script, takesNext := sedShortOptions(word.value[1:])
			inPlace, scriptGiven = inPlace || edits, scriptGiven || script
			// BSD sed takes the backup suffix as a separate, possibly empty word.
			if takesNext || edits && strings.HasSuffix(word.value, "i") && index+1 < len(words) && !words[index+1].dynamic && words[index+1].value == "" {
				index++
			}
		}
	}
	if !inPlace {
		return
	}
	if !scriptGiven && len(operands) > 0 {
		operands = operands[1:]
	}
	addOperands(operands, targets)
}

// sedShortOptions reads one word of short options. -e, -f and -l take the rest
// of the word or the next one, -i takes the rest as its backup suffix.
func sedShortOptions(cluster string) (inPlace, script, takesNext bool) {
	for index, letter := range cluster {
		switch letter {
		case 'i', 'I':
			return true, script, false
		case 'e', 'f':
			return inPlace, true, index == len(cluster)-1
		case 'l':
			return inPlace, script, false
		}
	}
	return inPlace, script, false
}

func dedupeDirectoryEntries(entries []DirectoryEntry) []DirectoryEntry {
	seen := make(map[DirectoryEntry]struct{}, len(entries))
	out := make([]DirectoryEntry, 0, len(entries))
	for _, entry := range entries {
		if _, ok := seen[entry]; ok {
			continue
		}
		seen[entry] = struct{}{}
		out = append(out, entry)
	}
	return out
}

func dedupeStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}
