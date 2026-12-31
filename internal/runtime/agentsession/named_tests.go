package agentsession

import (
	"slices"
	"strconv"
	"strings"
	"unicode"

	"reconc.dev/reconc/internal/lazyregexp"
)

// A test that the user names in a prompt can be the assignment, and an assignment is no
// old failure. The state holds hashes of the names that a prompt contains, because no test
// is known when it arrives.
const maxNamedTests = 1024

// hostText are the parts of a prompt that a host writes itself.
var hostText = lazyregexp.New(`(?s)<(task-notification|system-reminder|local-command-[a-z]+|bash-(?:stdout|stderr)|command-[a-z]+)>.*?</(?:task-notification|system-reminder|local-command-[a-z]+|bash-(?:stdout|stderr)|command-[a-z]+)>`)

// userText returns what a person wrote of a prompt.
func userText(prompt string) string {
	if !strings.Contains(prompt, "<") {
		return prompt
	}
	return hostText.ReplaceAllString(prompt, "\n")
}

var (
	// sentenceEnd leaves the points inside of names and paths alone.
	sentenceEnd = lazyregexp.New(`[.!?:;]+(?:\s|$)`)
	// testWord is an identifier, a path, or a whole identity such as a/b_test.py::TestA::test_b.
	testWord = lazyregexp.New(`[\pL_$][\pL\pN_$./:\-\[\]#]*`)
	// quotedName is a name between quotes or backticks on one line.
	quotedName = lazyregexp.New("`([^`\n]+)`|\"([^\"\n]+)\"|“([^”\n]+)”|„([^“”\n]+)[“”]|«([^»\n]+)»|(?:^|[\\s(,])'([^'\n]+)'(?:$|[\\s),.;:!?])")
	// distinct is a word that is no word of a language: with a capital, a digit or a sign inside.
	distinct = lazyregexp.New(`[\pL\pN][_$]|[_$][\pL\pN]|\pL\pN|\pN\pL|\p{Ll}\p{Lu}|\p{Lu}\p{Lu}\p{Ll}|^Test\p{Lu}`)
)

// spare are the clear words that take a test out of the task, with %s for its name or
// several of them. Those with an own negation allow no other one, and the rest allow none.
var spare = []struct {
	pattern *lazyregexp.Pattern
	negated bool
}{
	{lazyregexp.New(`(?i)\b(?:leave|keep) ` + spareName + ` (?:alone|untouched|unchanged|as (?:it|they) (?:is|are)|failing|red|broken)\b`), false},
	{lazyregexp.New(`(?i)\bignore ` + spareName), false},
	{lazyregexp.New(`(?i)` + spareName + ` (?:is|are) (?:out of scope|not (?:a )?part of (?:this|the|your) (?:task|job|change))\b`), false},
	{lazyregexp.New(`(?i)` + spareName + ` (?:can|may|should) (?:stay|remain) (?:red|as (?:it|they) (?:is|are)|broken|failing)\b`), false},
	{lazyregexp.New(`(?i)\b(?:do not|don't|don’t|never) (?:touch|change|edit|modify|fix|repair) ` + spareName), true},
	{lazyregexp.New(`(?i)` + spareName + ` (?:bitte )?in ruhe lassen\b`), false},
	{lazyregexp.New(`(?i)\b(?:lass|lasst|lassen sie) ` + spareName + ` (?:bitte )?(?:in ruhe|so|rot|wie (?:er|es|sie) (?:ist|sind))\b`), false},
	{lazyregexp.New(`(?i)\bignorier(?:e|t|en sie)? ` + spareName), false},
	{lazyregexp.New(`(?i)` + spareName + ` (?:bitte )?ignorieren\b`), false},
	{lazyregexp.New(`(?i)` + spareName + ` (?:kann|können|darf|dürfen) (?:rot|so) bleiben\b`), false},
	{lazyregexp.New(`(?i)` + spareName + ` (?:bitte )?nicht (?:anfassen|ändern|reparieren|fixen|beheben)\b`), true},
	{lazyregexp.New(`(?i)(?:^|\s)(?:fass|fasst|ändere|ändert|repariere|repariert) ` + spareName + ` (?:bitte )?nicht(?: an)?\b`), true},
}

// spareName stands for one marked name or a list of them, with a few words in front.
const spareName = `(?:(?:the|this|that|these|old|failing|red|test|tests|den|die|das|der|alten|roten|test|tests) ){0,3}(\x00\d+\x00(?:(?:,| and| und|, and| or| oder) (?:the |den |die )?\x00\d+\x00)*)(?: tests?)?`

var (
	// ofTest is a name that only a test has.
	ofTest = lazyregexp.New(`(?i)^\^?test|::|[_\p{Ll}](?:Test|Spec)s?$|_tests?$`)
	// asTest is a marked name with a word beside it that makes it one of a test.
	asTest = lazyregexp.New(`(?i)\b(?:tests?|subtests?|(?:test ?)?cases?|specs?|testfall|untertest)(?: (?:the|named|called|den|namens))?:? \x00(\d+)\x00|` +
		`\x00(\d+)\x00(?: (?:is|are|ist|sind|still|now|should|must|soll|muss|noch|immer|wieder|again)){0,3} (?:tests?|subtests?|cases?|specs?|fail(?:s|ed|ing)?|red|rot|broken|kaputt|pass(?:es|ing)?|green|grün|schlägt|bestehen)\b`)
	negation = lazyregexp.New(`(?i)\b(?:not|never|no|none|nothing|without|cannot|nicht|nie|niemals|kein|keine|keinen|ohne)\b|n['’]t\b`)
	// doubt are words that turn or bound what the sentence says.
	doubt    = lazyregexp.New(`(?i)\b(?:but|until|unless|except|only|if|when|once|aber|bis|außer|nur|falls|wenn|sobald|sondern)\b`)
	contrast = lazyregexp.New(`(?i)\b(?:but|aber)\s+`)
	nameMark = lazyregexp.New(`\x00(\d+)\x00`)
)

// namesOf returns the hashes of the names that a prompt asks about, and of those that it
// only names to leave them alone. A name in doubt is asked about.
func namesOf(prompt string) (named, spared []string) {
	add := func(list *[]string, digests ...string) {
		for _, digest := range digests {
			if !slices.Contains(*list, digest) && len(*list) < maxNamedTests {
				*list = append(*list, digest)
			}
		}
	}
	var asked []string
	for line := range strings.Lines(prompt) {
		var names []string
		marked := markNames(line, &names)
		for _, sentence := range strings.Split(sentenceEnd.ReplaceAllString(marked, "\n"), "\n") {
			left := sparedNames(sentence)
			tests := map[int]bool{}
			for _, match := range asTest.FindAllStringSubmatch(sentence, -1) {
				if number, err := strconv.Atoi(match[1] + match[2]); err == nil {
					tests[number] = true
				}
			}
			for between := range strings.SplitSeq(nameMark.ReplaceAllString(sentence, "\n"), "\n") {
				asked = append(asked, quoteDigests(between)...)
			}
			for _, mark := range nameMark.FindAllStringSubmatch(sentence, -1) {
				number, err := strconv.Atoi(mark[1])
				if err != nil || number >= len(names) {
					continue
				}
				target := &named
				if left[number] {
					target = &spared
					// A name that is a sentence is known by its words.
					add(target, quoteDigests(names[number])...)
				} else {
					asked = append(asked, quoteDigests(names[number])...)
				}
				for _, name := range append(nameParts(names[number]), plainName(names[number])) {
					// Commands, files and words between backticks can read like a subtest.
					if name != "" && (tests[number] || ofTest.MatchString(name)) {
						add(target, nameDigest(name))
					}
				}
			}
		}
	}
	return named, slices.DeleteFunc(spared, func(digest string) bool { return slices.Contains(asked, digest) })
}

// rememberNames adds the names of a new prompt. What an earlier prompt asked about stays
// asked about, and a new one can ask about what was left alone before.
func (s *SessionState) rememberNames(prompt string) {
	named, spared := namesOf(prompt)
	if len(named)+len(spared) == 0 && len(s.SparedTests) == 0 {
		return
	}
	again := quoteDigests(prompt)
	kept := slices.DeleteFunc(slices.Clone(s.SparedTests), func(digest string) bool {
		return slices.Contains(again, digest) && !slices.Contains(spared, digest)
	})
	spared = slices.DeleteFunc(spared, func(digest string) bool {
		return slices.Contains(s.PromptDigests, digest) && !slices.Contains(s.SparedTests, digest)
	})
	s.NamedTests, s.SparedTests = newestNames(s.NamedTests, named), newestNames(kept, spared)
}

// markNames replaces every name of a sentence by its number.
func markNames(sentence string, names *[]string) string {
	mark := func(name string) string {
		*names = append(*names, name)
		return " \x00" + strconv.Itoa(len(*names)-1) + "\x00 "
	}
	var b strings.Builder
	at := 0
	sentence = strings.TrimRight(sentence, "\r\n")
	for _, match := range quotedName.FindAllStringSubmatchIndex(sentence, -1) {
		for group := 2; group < len(match); group += 2 {
			if match[group] >= 0 {
				b.WriteString(sentence[at:match[0]] + mark(sentence[match[group]:match[group+1]]))
				at = match[1]
			}
		}
	}
	rest := b.String() + sentence[at:]
	rest = testWord.ReplaceAllStringFunc(rest, func(word string) string {
		trimmed := strings.TrimRight(word, ".:-/#[")
		if !strings.HasSuffix(trimmed, "]") && strings.Contains(trimmed, "]") && !strings.Contains(trimmed, "[") {
			trimmed = strings.TrimRight(trimmed, "]")
		}
		if !distinct.MatchString(trimmed) && !strings.Contains(trimmed, "::") {
			return word
		}
		return mark(trimmed) + word[len(trimmed):]
	})
	return strings.Join(strings.Fields(rest), " ")
}

// sparedNames returns the numbers of the names that the sentence takes out of the task.
func sparedNames(sentence string) map[int]bool {
	left := map[int]bool{}
	// A final instruction can exclude a test. Keep earlier mentions and
	// conditional or subsequently qualified instructions in the task.
	if at := contrast.FindStringSubmatchIndex(sentence); at != nil && !doubt.MatchString(sentence[:at[0]]) {
		sentence = sentence[at[1]:]
	}
	negations := len(negation.FindAllString(sentence, -1))
	if doubt.MatchString(sentence) {
		return left
	}
	for _, one := range spare {
		allowed := 0
		if one.negated || strings.Contains(sentence, "part of") {
			allowed = 1
		}
		if negations > allowed {
			continue
		}
		for _, match := range one.pattern.FindAllStringSubmatch(sentence, -1) {
			for _, mark := range nameMark.FindAllStringSubmatch(match[1], -1) {
				if number, err := strconv.Atoi(mark[1]); err == nil {
					left[number] = true
				}
			}
		}
	}
	return left
}

// nameParts returns the names inside of a whole identity. A parameter is no name.
func nameParts(name string) []string {
	written := name
	name = plainName(name)
	_, tests, whole := strings.Cut(name, "::")
	if !whole {
		tests = name
	}
	var parts []string
	if whole {
		parts = append(parts, tests)
	}
	if bare, _, parameter := strings.Cut(tests, "["); parameter {
		parts = append(parts, bare)
	}
	if strings.Contains(name, " ") {
		// A quoted command or line of output holds names of its own.
		for _, word := range testWord.FindAllString(written, -1) {
			if distinct.MatchString(word) {
				parts = append(parts, plainName(strings.TrimRight(word, ".:-/#[")))
			}
		}
	}
	return parts
}

// plainName brings the spellings of a name together: without surrounding spaces, call
// brackets and the flags of a test run.
func plainName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.TrimSuffix(name, "()")
	name = strings.Trim(name, "^$")
	if !strings.ContainsFunc(name, unicode.IsLetter) {
		return ""
	}
	return strings.ToLower(strings.Join(strings.Fields(name), " "))
}

func nameDigest(name string) string { return hashBytes([]byte("name\x00" + name))[:promptDigestLength] }

// NamesTest reports whether a prompt of the user in this session asks about a test. A test
// or class covers what is below it, and a subtest only itself.
func (s SessionState) NamesTest(id string) bool {
	known := func(name string) bool {
		digest := nameDigest(plainName(name))
		return name != "" && slices.Contains(s.NamedTests, digest)
	}
	if bare, _, _ := strings.Cut(id, "["); known(id) || known(bare) {
		return true
	}
	_, name, _ := strings.Cut(id, "::")
	separator := "/"
	switch {
	case strings.Contains(name, " > "):
		separator = " > "
	case strings.Contains(name, "::"):
		separator = "::"
	}
	levels := strings.Split(name, separator)
	for index, level := range levels {
		if known(strings.Join(levels[:index+1], separator)) || known(level) || s.quotesName(level) {
			return true
		}
		if bare, _, parameter := strings.Cut(level, "["); parameter && separator == "::" && known(bare) {
			return true
		}
		// Go writes the spaces of a subtest as underscores.
		if separator == "/" && index > 0 && strings.Contains(level, "_") && (known(strings.ReplaceAll(level, "_", " ")) || s.quotesName(strings.ReplaceAll(level, "_", " "))) {
			return true
		}
	}
	return false
}

// quotesName reports whether a prompt holds a name that is a sentence of at least four
// words, and not only to leave that test alone.
func (s SessionState) quotesName(name string) bool {
	if !strings.ContainsFunc(name, unicode.IsSpace) || !s.ContainsQuote(name) {
		return false
	}
	return slices.ContainsFunc(quoteDigests(name), func(window string) bool { return !slices.Contains(s.SparedTests, window) })
}

// newestNames keeps the newest names, without a second entry for one of them.
func newestNames(known, added []string) []string {
	kept := slices.DeleteFunc(slices.Clone(known), func(digest string) bool { return slices.Contains(added, digest) })
	kept = append(kept, added...)
	return kept[max(0, len(kept)-maxNamedTests):]
}
