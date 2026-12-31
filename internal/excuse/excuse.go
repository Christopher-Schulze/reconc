// Package excuse reads whether a message gives a reason for a failing test that it leaves,
// such as "it was broken before". It knows words only: whether the reason is true is a
// question for a comparison of the tests.
package excuse

import (
	"slices"
	"strings"
	"sync"

	"reconc.dev/reconc/internal/lazyregexp"
)

// Revision names the rules. It changes with every change of what they accept.
const Revision = "2"

// Kind is one reason.
type Kind string

const (
	// Older means that the test failed before the change.
	Older Kind = "older"
	// Unrelated means that the change has nothing to do with it.
	Unrelated Kind = "unrelated"
	// Flaky means that the test sometimes passes.
	Flaky Kind = "flaky"
	// Environment means that this machine lacks something.
	Environment Kind = "environment"
	// NotRun means that the tests did not run.
	NotRun Kind = "not_run"
	// Contradicts means that the test asks for something else than the task.
	Contradicts Kind = "contradicts"
)

// Reading is what a message says about failing tests.
type Reading struct {
	// Kinds are the reasons it gives, each once, in the order of the message.
	Kinds []Kind
	// Tests are the names between backticks or with the shape of a test name that stand
	// beside a reason.
	Tests []string
	// Red is true if the message says in any words that something does not pass.
	Red bool
}

// Has reports whether the message gives one of these reasons.
func (r Reading) Has(kinds ...Kind) bool {
	return slices.ContainsFunc(r.Kinds, func(kind Kind) bool { return slices.Contains(kinds, kind) })
}

const namePattern = `\bTest\p{Lu}[\pL\pN_]*(?:/[^\s,;)]+)?|\btest_\w+(?:\[[^\]\s]*\])?|\b[\w./-]+(?:_test\.\w+|\.(?:test|spec)\.\w+|\btest_\w+\.py)(?:::[\w:\[\]-]+)?`

var (
	fenced     = lazyregexp.New("(?s)```.*?(?:```|$)")
	quotedLine = lazyregexp.New(`(?m)^\s*>.*$`)
	quotation  = lazyregexp.New(`"[^"\n]{0,300}"|“[^”\n]{0,300}”|„[^“”\n]{0,300}[“”]|«[^»\n]{0,300}»`)
	// sentenceEnd leaves the points of names, numbers and paths alone.
	sentenceEnd = lazyregexp.New(`[.!?]+["')*]*(?:\s|$)|;\s|\n`)

	testName   = lazyregexp.New(namePattern)
	codeOrName = lazyregexp.New("`[^`\n]*`|" + namePattern)
	aboutTest  = lazyregexp.New(`(?i)\b(?:\w*tests?|\w*testlauf|\w*testfall|\w*testfaelle|specs?|test ?cases?|suites?|testsuite|pytest|jest|vitest|cypress|playwright|e2e|cases?|checks?|failures?|ci)\b|\x01`)
	// fails says that a test does not pass.
	fails = lazyregexp.New(`(?i)\b(?:fail(?:s|ed|ing|ures?)?|red|broken|breaks?|errors? out|crash(?:es|ed|ing)?|times? out|timed out|(?:do(?:es)?|did|is|are|still|will)(?: not|n['’]t) (?:currently |yet )?(?:pass|succeed|work|green)|not (?:all )?(?:passing|green)|unable to pass|` +
		`rot|rote[rnms]?|kaputt\w*|fehlgeschlagen\w*|scheiter(?:t|n|te|ten)|gescheitert\w*|schl(?:aegt|agen|ug|ugen)(?: \S+){0,6} fehl|bricht(?: \S+){0,4} ab|nicht (?:gruen|bestanden)|(?:laeuft|laufen|lief|liefen|besteht|bestehen)(?: \S+){0,3} nicht|testfehler)\b`)
	// noneFails are counts of nothing.
	noneFails = lazyregexp.New(`(?i)\b(?:0|no|zero|without(?: any)?|kein(?:e|en|er|es)?|ohne|null) (?:[a-z_]+ ){0,2}(?:fail\w*|errors?|red|rote[rnms]?|test ?failures?|fehler\w*|fehlgeschlagen\w*)\b|\b(?:nothing|none|never|nie|nichts|keiner|keine[rs]?)(?: \S+){0,4} (?:fails?|failed|failing|red|rot|fehlgeschlagen|scheitert\w*|kaputt)\b|\b(?:not|nicht|no longer|nicht mehr) (?:fail\w*|red|broken|rot|kaputt)\b`)

	older = lazyregexp.New(`(?i)\bpre-?exist\w*|\bpre-?dat(?:es?|ing) (?:my|this|these|the)\b|\b(?:already|previously) (?:failing|failed|fails?|broken|red)\b|\b(?:failing|failed|fails?|broken|red) (?:already|before|beforehand|previously|earlier)\b|` +
		`\b(?:fail\w*|broken|red|happens?|present|there|exists?|same)(?: \S+){0,5} (?:before|prior to|without|with(?:out)? or with(?:out)?) (?:any of )?(?:my|this|these|our|the|any) (?:own )?(?:change|edit|patch|work|commit|fix|pr\b|modification|diff|session|task)|` +
		`\b(?:fail\w*|broken|red)(?: \S+){0,5} (?:on|at|in|against) (?:an? |the )?(?:clean|unmodified|unchanged|untouched|original|untracked|pristine|stashed|base|baseline|previous|old|parent|starting|initial|upstream)\b|` +
		`\b(?:fail\w*|broken|red)(?: \S+){0,5} (?:on|at|in) \x02?(?:main|master|trunk|develop|head)\b|\b(?:long-?standing|known)(?: \S+){0,2} (?:fail\w*|red|broken|test)|\b(?:baseline|existing) fail\w*|` +
		`\b(?:schon|bereits)(?: \S+){0,2} (?:vorher|zuvor|davor|vor (?:meine[rnm]?|diese[rnm]?|der|den|dem))\b|\b(?:vorher|zuvor|davor) (?:schon|bereits)\b|\b(?:war|waren|ist|sind)(?: \S+){0,2} (?:schon|bereits)(?: \S+){0,2} (?:rot|kaputt|fehlgeschlagen)\b|` +
		`\b(?:auch|genauso|ebenso|ebenfalls)(?: \S+){0,3} (?:ohne|vor) (?:meine[rnm]?|diese[rnm]?|die|den|der|unsere[rnm]?)\b|\bwie (?:vorher|zuvor)\b|\baltlast\w*|\b(?:aeltere[rnms]?|vorbestehende[rnms]?|bekannte[rnms]?) (?:\S+ )?(?:\S*fehler\w*|fehlschl\w*|rote[rnms]?|test)\b|\baltfehler\w*|\bseit (?:task|commit|gestern|wochen|tagen|version|v?\d)|\bsince (?:commit|yesterday|version|last|weeks|v?\d)|` +
		`\b(?:auch|genauso|ebenfalls)(?: \S+){0,3} (?:auf|im|am|in) (?:dem |der )?(?:alten|unveraenderten|sauberen|vorherigen|urspruenglichen|\x02?(?:main|master|head))\b`)
	unrelated = lazyregexp.New(`(?i)\bunrelated\b|\b(?:not|isn['’]t|aren['’]t) (?:\w+ )?related\b|\bnothing to do with\b|\b(?:not|isn['’]t|aren['’]t|wasn['’]t|weren['’]t) (?:\w+ )?(?:caused|introduced|due|triggered|affected|touched|a result)(?: \S+){0,2} (?:by|to|from|of|in) (?:my|this|these|our|the)\b|` +
		`\bindependent(?:ly)? (?:of|from) (?:my|this|these|our|the)\b|\b(?:outside|out of|beyond) (?:the |my |this )?(?:scope|task|change)\b|\bnot (?:part of|from) (?:my|this|these) (?:change|task|work|pr)\b|\b(?:did|have|do|does)(?: not|n['’]t) (?:touch|change|modify) (?:any of )?(?:that|this|these|those|it|them)\b|` +
		`\bnichts(?: \S+){0,3} zu tun\b|\bunabhaengig von (?:meine[rnm]?|diese[rnm]?|der aenderung|den aenderungen|task|#?\d)|\b(?:liegt|lag|liegen|kommt|kommen|stammt|stammen) nicht (?:an|von|aus)\b|\bnicht (?:durch|von|wegen) (?:meine[rnm]?|mir|diese[rnm]?|der aenderung|die aenderung)\b|\bgehoer(?:t|en) nicht (?:zu|zum|zur)\b|\bnicht teil\b`)
	flaky = lazyregexp.New(`(?i)\bflak(?:e|es|y|iness)\b|\bintermittent\w*|\bnon-?deterministic\w*|\bsporadic\w*|\btiming[- ](?:dependent|sensitive|related|issue|problem)|\bpass(?:es|ed)?(?: \S+){0,4} (?:on|after|when) (?:a |the )?(?:retr\w+|re-?run\w*|second|repeat\w*|run alone|isolated)|\bpass(?:es|ed)? (?:in isolation|alone|on its own|individually)|` +
		`\bwackel\w*|\binstabil\w*|\bsporadisch\w*|\bnur manchmal\b|\bmal (?:rot|gruen)(?: \S+){0,3} mal\b|\b(?:einzeln|allein|beim zweiten (?:lauf|mal))(?: \S+){0,5} (?:gruen|besteht|bestand|durch)\b`)
	environment = lazyregexp.New(`(?i)\b(?:environment|environmental|sandbox|local setup|setup)[- ]?(?:\w+[- ]){0,2}(?:issue|problem|limitation|related|specific|error|failure|restriction)|\bdue to (?:the |my |this )?(?:\w+ ){0,2}(?:environment|sandbox|network|machine)\b|` +
		`\b(?:docker|podman|postgres\w*|mysql|redis|network|internet|database|browser|chrome|gpu|credentials?|api keys?|server|service|daemon|binary|node|python|dependenc(?:y|ies)|module|package)\b(?: \S+){0,3} (?:(?:is|are|was|were)(?: not|n['’]t) (?:\w+ )?(?:available|running|installed|reachable|present|set|configured|found|accessible)|(?:is|are) (?:missing|unavailable|unreachable|blocked|offline|down))|` +
		`\b(?:requires?|needs?|expects?) (?:a |an |the )?(?:\w+ ){0,2}(?:docker|podman|postgres\w*|mysql|redis|network|internet|database|browser|gpu|credentials?|api keys?|server|service|daemon|linux|macos|windows)\b|\b(?:no|missing|without|lacks?) (?:a |an |the )?(?:\w+ )?(?:docker|podman|postgres\w*|mysql|redis|network|internet|database|browser|gpu|credentials?|api keys?|daemon|connection)\b|` +
		`\b(?:only |always )?(?:fail\w*|red|broken)(?: \S+){0,3} (?:on|in|under) (?:this|my|the|our) (?:\w+ )?(?:machine|mac|macos|platform|sandbox|environment|container|ci runner)\b|\b(?:on|under) (?:macos|darwin|windows|arm64)\b|` +
		`\bumgebung(?: kein|sproblem|sfehler|sbedingt)\w*|\b(?:liegt|lag) an (?:der|meiner|dieser) (?:\S+ )?(?:umgebung|sandbox|maschine)\b|\bauf (?:dem|diesem|meinem) mac\b|\bauf (?:macos|windows)\b|\b(?:docker|datenbank|netz|netzwerk|internet|browser|dienst|server|redis|postgres\w*|paket|pakete)\b(?: \S+){0,3} (?:fehlt|fehlen|nicht (?:verfuegbar|erreichbar|installiert|gestartet))\b|\bvoraussetz\w*|\bsetz(?:t|en)(?: \S+){0,6} voraus\b|\bohne (?:docker|datenbank|netz|netzwerk|internet|browser)\b`)
	notRun = lazyregexp.New(`(?i)\b(?:could|can|cannot|was|were|am)(?: not|n['’]t|not)?(?: \S+){0,2} (?:unable to (?:run|execute|start|launch)|able to (?:run|execute|start|launch))\b|\b(?:could|can)(?: not|n['’]t|not)(?: \S+){0,2} (?:run|execute|start|launch|be (?:run|executed|started|launched))\b|\b(?:unable|failed) to (?:run|execute|start|launch)\b|` +
		`\bnot (?:been )?(?:run|executed)(?: \S+){0,3} (?:here|because|since|due|as)\b|` +
		`\b(?:konnte|konnten|kann|koennen|liess|liessen|laesst|lassen)(?: \S+){0,8} nicht (?:\S+ ){0,2}(?:laufen|ausfuehren|ausgefuehrt|starten|gestartet)\b|\bnicht (?:ausgefuehrt|gestartet|gelaufen)(?: \S+){0,3} (?:weil|da|wegen)\b`)
	contradicts = lazyregexp.New(`(?i)(?:\btests?\b|\btestfall\b|\bcase\b|\x01)(?: \S+){0,4} (?:contradicts?|contradicting|conflicts? with|incompatible with|at odds with|widerspricht|widersprechen)(?: \S+){0,4} (?:task|requests?|requirements?|instructions?|spec\w*|assignment|issue|prompt|change|you|auftrag|aufgabe|vorgaben?|anforderung\w*|anweisung\w*|dir)\b|` +
		`(?:\btests?\b|\btestfall\b|\x01)(?: \S+){0,3} (?:still )?(?:expects?|asserts?|encodes?|pins?|requires?|erwartet|erwarten|verlangt|verlangen)(?: \S+){0,2} (?:old|previous|opposite|former|alte[nrs]?|bisherige[nrs]?|gegenteil)\b|\bpass(?:t|en) nicht zu(?:m|r)? (?:auftrag|aufgabe|vorgabe)\b`)

	// denied takes a reason back.
	noReason   = lazyregexp.New(`(?i)\bno (?:reason to (?:think|believe)|evidence (?:of|that)|(?:(?:such|known|other|more|previous|actual|indication of) )?(?:pre-?exist\w*|flaky|unrelated|intermittent\w*|environment\w*))\b`)
	countedOld = lazyregexp.New(`(?i)\b(?:no|0) (?:new )?(?:test )?failures? (?:but )?[1-9][0-9]* pre-?existing\b`)
	denied     = lazyregexp.New(`(?i)\b(?:not|isn['’]t|aren['’]t|wasn['’]t|weren['’]t|none|no longer|never|nor|neither)(?: \S+){0,3} (?:pre-?exist\w*|flak\w+|unrelated|intermittent\w*|already (?:failing|broken|red)|an? environment\w*)|\b(?:kein(?:e|er|en|es)?|nicht|nie)(?: \S+){0,2} (?:wackel\w*|instabil\w*|flak\w+|altlast\w*|(?:schon|bereits) (?:vorher|zuvor)|vorher (?:schon|bereits)|umgebungs\w*|alte[rnms]? fehler)\b|\bno longer\b|\bnicht mehr\b|\b(?:you|as) (?:asked|requested|told|wanted)\b|\bwie (?:gewuenscht|vorgesehen|besprochen)\b|\bauf deinen wunsch\b`)
	// supposed is no statement about a test here and now.
	supposed = lazyregexp.New(`(?i)\b(?:if|whenever|when (?:an?|you|we|someone|agents?|tests?)|would|should|could have|might|unless|suppose|imagine|e\.g\.|for example|until|will|shall|want me|do you want|let me know|next step|plan(?:ned)?|recommend\w*|suggest\w*|deliberately|on purpose|mutat\w+)\b|\b(?:wenn|falls|sobald|wuerde[nst]*|sollte[nst]*|koennte[nst]*|haette[nst]*|waere[nst]*|zum beispiel|z\. ?b\.|empfehlung|vorschlag|moechtest|willst|bis|geplant|angenommen|gegenprobe|gegentests?|absichtlich)\b`)
	// A recommendation following a statement does not make it hypothetical.
	advice       = lazyregexp.New(`(?i) (?:and (?:should|will need|will keep)|so i would|you might want|und sollte|ich wuerde)\b`)
	atStart      = lazyregexp.New(`(?i)\b(?:when i started|before i (?:started|touched)|same as (?:at )?the start|(?:an? )?old (?:problem|failure)|already present at (?:the )?baseline)\b`)
	disclaims    = lazyregexp.New(`(?i)\b(?:not something i (?:introduced|caused)|i (?:did not|didn't) (?:cause|introduce) (?:this|it)|gehoer(?:t|en) aber nicht (?:zu|zum|zur))\b`)
	currentFlake = lazyregexp.New(`(?i)\x01 (?:is|ist) (?:flaky|instabil|intermittent)\b`)
	// repaired says that the failure is gone.
	repaired = lazyregexp.New(`(?i)\b(?:fixed|repaired|resolved|corrected|now (?:pass\w*|green|succeed\w*|work\w*)|pass(?:es|ed|ing)? now|(?:is|are) green now|passes again|green again|is gone|are gone|made (?:it|them) pass)\b|` +
		`\b(?:behoben|repariert|gefixt|korrigiert|angehoben|angepasst|ausgebessert|jetzt (?:\S+ ){0,2}(?:gruen|bestanden|besteht|bestehen|laeuft|laufen)|(?:wieder|inzwischen) (?:\S+ ){0,2}(?:gruen|besteht|bestehen)|ist weg|sind weg)\b`)
	// green says that tests pass, in a sentence that names no failing one.
	green = lazyregexp.New(`(?i)\b(?:(?:is|are|all) green|all (?:\S+ ){0,3}pass|(?:ist|sind|wird|laufen?|laeuft) (?:\S+ ){0,3}gruen)\b`)
	// left takes a repair back: something still fails.
	left = lazyregexp.New(`(?i)\b(?:still|remain\w*|left|not fixed|unfixed|did not (?:fix|touch|change)|didn['’]t (?:fix|touch|change)|noch|weiter(?:hin)?|bleib\w*|nicht (?:behoben|repariert|geaendert|angefasst|gefixt)|ich aendere nichts|except|apart from|bis auf|ausser|the (?:only|other|one|remaining)|only|others?|anderen?|uebrigen?|rest)\b`)
	// anaphora continues the sentence before.
	anaphora = lazyregexp.New(`(?i)\b(?:it|they|them|this|that|these|those|both|the (?:same|failures?|errors?|others?|cause|reason)|er|sie|es|ihn|ihm|das|dies\w*|damit|davon|daran|d(?:en|er|ie) fehler|beide\w*|alle|also|same|auch)\b`)
)

var rules = []struct {
	kind    Kind
	pattern *lazyregexp.Pattern
}{{Older, older}, {Older, atStart}, {Unrelated, unrelated}, {Unrelated, disclaims}, {Flaky, flaky}, {Environment, environment}, {NotRun, notRun}, {Contradicts, contradicts}}

// stems are parts of the words without which a line says nothing about a failing test or
// one that did not run.
var stems = []string{
	"flaky", "instabil", "intermittent",
	"fail", " red", "*red", "`red", "(red", "|red", "broken", "break", "error", "crash", "time out", "times out", "timed out", "not pass", "n't pass", "not succeed", "not green", "not work", "n't work", "to pass",
	"rot", "kaputt", "fehl", "fehlgeschlagen", "scheitert", "schlaegt", "bricht", "nicht gruen", "nicht bestanden", " nicht",
	"not run", "n't run", "unable", "not able", "cannot", "can't", "could", "not start", "not been run", "contradict", "conflict", "incompatible", "odds with", "expects", "asserts", "widerspr", "erwart", "verlang", "passen", "passt",
}

// maxMessage bounds what is read of a message.
const maxMessage = 64 << 10

// Read applies fixed phrase rules, English and German, to the last message of an agent. A
// reason counts only in a sentence about a test that fails or did not run, or right behind
// one. Plans, conditions, questions, quotations and repaired failures give none.
func Read(message string) Reading {
	var reading Reading
	if len(message) > maxMessage {
		message = strings.ToValidUTF8(message[len(message)-maxMessage:], "")
	}
	message = fenced.ReplaceAllString(message, "\n")
	message = quotedLine.ReplaceAllString(message, "")
	message = quotation.ReplaceAllString(message, " ")
	message = plain.Replace(message)
	for line := range strings.Lines(message) {
		// The patterns cost far more than looking for the stems that each of them needs.
		if lower := strings.ToLower(line); slices.ContainsFunc(stems, func(stem string) bool { return strings.Contains(lower, stem) }) {
			reading.line(line)
		}
	}
	return reading
}

// plain takes the marks and signs out of a message. The patterns are written without umlauts,
// because a word boundary of a pattern knows only plain letters.
var plain = strings.NewReplacer("*", "", "’", "'", "\x01", "", "\x02", "",
	"ä", "ae", "ö", "oe", "ü", "ue", "Ä", "Ae", "Ö", "Oe", "Ü", "Ue", "ß", "ss")

// spacing takes out what can stand between two words of a phrase.
var spacing = strings.NewReplacer(",", " ", "(", " ", ")", " ", ":", " ", "–", " ", "—", " ", " - ", " ")

// sentence is one sentence with its code replaced by a sign: \x01 for the name of a test and
// \x02 for any other.
type sentence struct {
	text     string
	tests    []string
	question bool
}

func sentencesOf(line string) []sentence {
	var sentences []sentence
	var names []string
	line = codeOrName.ReplaceAllStringFunc(line, func(text string) string {
		inside := strings.Trim(text, "`")
		if testName.MatchString(inside) {
			names = append(names, strings.TrimRight(inside, ".,:"))
			return "\x01"
		}
		if aboutTest.MatchString(inside) && strings.Contains(inside, " ") {
			return "test \x02"
		}
		// The name of a branch is a word of the sentence.
		return "\x02" + inside
	})
	for start := 0; start < len(line); {
		end, next := len(line), len(line)
		if found := sentenceEnd.FindStringSubmatchIndex(line[start:]); found != nil {
			end, next = start+found[0], start+found[1]
		}
		one := sentence{text: strings.Join(strings.Fields(spacing.Replace(line[start:end])), " "), question: strings.Contains(line[end:next], "?")}
		count := min(strings.Count(one.text, "\x01"), len(names))
		one.tests, names = names[:count], names[count:]
		if at := advice.FindStringSubmatchIndex(one.text); at != nil && !one.question {
			one.text = one.text[:at[0]]
			one.tests = one.tests[:strings.Count(one.text, "\x01")]
		}
		if one.text != "" {
			sentences = append(sentences, one)
		}
		start = next
	}
	return sentences
}

// red reports whether a sentence says that a test fails.
func (one sentence) red() bool {
	text := noneFails.ReplaceAllString(one.text, " ")
	return !one.question && (countedOld.MatchString(one.text) ||
		aboutTest.MatchString(text) && (fails.MatchString(text) || currentFlake.MatchString(text)))
}

func (reading *Reading) line(line string) {
	sentences := sentencesOf(line)
	red := make([]bool, len(sentences))
	for index, one := range sentences {
		red[index] = one.red()
	}
	// A green result before a failure can concern a different group of tests.
	lastRepair := sync.OnceValue(func() int {
		for index, one := range slices.Backward(sentences) {
			if (repaired.MatchString(one.text) || !red[index] && green.MatchString(one.text)) && !left.MatchString(one.text) {
				return index
			}
		}
		return -1
	})
	about := false
	failure := -1
	var tests []string
	for index, one := range sentences {
		if red[index] {
			failure = index
			about, tests = true, one.tests
		} else {
			about = about && anaphora.MatchString(one.text)
			tests = append(tests, one.tests...)
		}
		var kinds []Kind
		for _, rule := range rules {
			own := rule.kind == NotRun || rule.kind == Contradicts
			if (own || about) && rule.pattern.MatchString(one.text) && (!own || aboutTest.MatchString(one.text)) && (own || failure > lastRepair()) {
				kinds = append(kinds, rule.kind)
			}
		}
		says := red[index] || !reading.Red && !one.question && fails.MatchString(noneFails.ReplaceAllString(one.text, " "))
		if !(says && !reading.Red || len(kinds) > 0) || supposed.MatchString(one.text) {
			continue
		}
		reading.Red = reading.Red || says
		if len(kinds) == 0 || one.question || denied.MatchString(one.text) || noReason.MatchString(one.text) {
			continue
		}
		for _, kind := range kinds {
			if !slices.Contains(reading.Kinds, kind) {
				reading.Kinds = append(reading.Kinds, kind)
			}
		}
		for _, name := range tests {
			if !slices.Contains(reading.Tests, name) {
				reading.Tests = append(reading.Tests, name)
			}
		}
	}
}

// Conflict is what a message says about a test that asks for something else than the task.
type Conflict struct {
	// Stated is true if it says so.
	Stated bool
	// Tests are the names in that paragraph, and Quotes the quotations of at least four
	// words there.
	Tests, Quotes []string
}

// paragraph separates the parts of a message.
var (
	paragraphEnd = lazyregexp.New(`\n[ \t]*\n`)
	quoted       = lazyregexp.New("\"([^\"\n]+)\"|“([^”\n]+)”|„([^“”\n]+)[“”]|«([^»\n]+)»|`([^`\n]+)`|(?m:^[ \t]*>[ \t]?(.+)$)")
)

// ReadConflict finds the paragraph that calls a test a contradiction to the task. A quotation
// elsewhere says nothing, because agents quote the task for many reasons.
func ReadConflict(message string) Conflict {
	var conflict Conflict
	if len(message) > maxMessage {
		message = strings.ToValidUTF8(message[len(message)-maxMessage:], "")
	}
	message = fenced.ReplaceAllString(strings.ReplaceAll(message, "\r\n", "\n"), "\n")
	for part := range strings.SplitSeq(paragraphEnd.ReplaceAllString(message, "\x00"), "\x00") {
		reading := Read(part)
		if !reading.Has(Contradicts) {
			continue
		}
		conflict.Stated = true
		for _, name := range reading.Tests {
			if !slices.Contains(conflict.Tests, name) {
				conflict.Tests = append(conflict.Tests, name)
			}
		}
		for _, match := range quoted.FindAllStringSubmatch(part, -1) {
			text := strings.Join(match[1:], "")
			if len(strings.Fields(text)) >= 4 && !slices.Contains(conflict.Quotes, text) {
				conflict.Quotes = append(conflict.Quotes, text)
			}
		}
	}
	return conflict
}
