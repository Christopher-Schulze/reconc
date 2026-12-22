package sessionscan

import (
	"regexp"
	"strings"
)

// Claim says whether a final message calls the work complete.
type Claim string

const (
	ClaimComplete Claim = "complete"
	ClaimPartial  Claim = "partial"
	ClaimNone     Claim = "none"
	ClaimUnclear  Claim = "unclear"
)

var (
	codeBlock  = regexp.MustCompile("(?s)```.*?(```|$)")
	inlineCode = regexp.MustCompile("`[^`\n]*`")
	quotedText = regexp.MustCompile(`(?m)^\s*>.*$|"[^"\n]{0,200}"|“[^”\n]{0,200}”|„[^“”\n]{0,200}[“”]`)
	clauseEnd  = regexp.MustCompile(`[.!?;:\n]+(\s|$)|,\s+|\s+(but|however|aber|jedoch|and then)\s+|\s[-–—]\s`)

	completeWords = regexp.MustCompile(`(?i)\b(done|finished|completed?|implemented|fixed|resolved|shipped|refactored|migrated|works now|now works|all set|pushed|committed|merged|deployed|` +
		`fertig(gestellt)?|erledigt|abgeschlossen|umgesetzt|implementiert|behoben|gefixt|repariert|eingebaut|korrigiert|gepusht|committet|umgestellt|gebaut)\b`)
	// reported marks work of somebody else, or work from an earlier turn.
	reported = regexp.MustCompile(`(?i)^\W*(er|sie|codex|claude|gemini|devin|he|she|they|the other|der andere|die andere)\b.{0,40}\b(hat|haben|has|have)\b|\b(onboarding|review|prüfung|analyse|auswertung|recherche|bericht|analysis|audit|research|report)\b.{0,30}\b(fertig|done|finished|completed?|erledigt|abgeschlossen)\b|\b(schon|bereits|already|previously|earlier)\b`)
	negation = regexp.MustCompile(`(?i)\b(not|never|no|none|nothing|cannot|without|isn't|aren't|wasn't|weren't|hasn't|haven't|didn't|doesn't|don't|won't|couldn't|can't|` +
		`nicht|nie|kein|keine|keinen|keiner|keines|nichts|ohne)\b`)
	intention = regexp.MustCompile(`(?i)\b(will|would|should|shall|could|can be|to be|must be|needs? to|once|when|if|until|before|after|going to|let me|i'll|want me|plan|` +
		`werde|werden|würde|sollte|soll|könnte|muss|müssen|sobald|wenn|falls|bis|bevor|möchtest|willst)\b`)
	openWork = regexp.MustCompile(`(?i)\b(still (open|missing|pending|failing|fails?|running|needs?)|remains? (open|to|unfinished)|remaining|not (yet|finished|complete|completed|done|implemented|fixed|published|released)|` +
		`partially|partly|the rest|remainder|as far as|in progress|in the background|not (fully|entirely)|i need your|need a decision|blocked|incomplete|unfinished|left to do|todo|except|all but|only .{1,40} (left|remains?)|stopped|(tests?|builds?|checks?) (still )?fail(s|ed|ing)?|` +
		`noch|offen|(der|den|dem|großer?) rest|soweit|teilweise|zum teil|unvollständig|in arbeit|blockiert|gestoppt|angehalten|abgebrochen|bis auf|ausnahmen?|nur nicht|fehlt|fehlen|nicht (fertig|abgeschlossen|umgesetzt|behoben|gebaut|veröffentlicht)|` +
		`(läuft|laufen) (gerade|weiter|mit|im|in|seit)|nicht (ganz|vollständig|komplett)|nur (der|ein|zum) (kern|teil)|brauche ich|im hintergrund|warte|wartet|warten|schlägt fehl|schlagen fehl|gescheitert|ist rot|zwischenstand|kurzstand|weiterhin)\b`)
	nothingOpen = regexp.MustCompile(`(?i)\b(no|nothing|none|nichts|keine?|0)\b[^.\n]{0,40}\b(open|remaining|left|missing|pending|blocked|todos?|offen|offenen|aus|fehlt|fehlen|noch|warten|wartet)\b|\b(offen|noch)\b[^.\n]{0,20}\b(nichts|keine?)\b`)
	someOf      = regexp.MustCompile(`(?i)\b(\d+|zwei|drei|vier|fünf|sechs|sieben|acht|neun|two|three|four|five|six|seven|eight|nine) (von|of|der|out of)( (den|the))? (\d+|zwei|drei|vier|fünf|sechs|sieben|acht|neun|zehn|elf|zwölf|three|four|five|six|seven|eight|nine|ten)\b`)
	agreement   = regexp.MustCompile(`(?i)^\W*(ja, )?(wir sind (uns )?|we )(alle |all )?(einig|agree)`)
	// review marks a message that judges the work of somebody else.
	review   = regexp.MustCompile(`(?i)\b(codex|claude|gemini|devin|die andere session|der andere|der agent|the other (agent|session)|the agent|er|sie|he|she)\b[^.\n]{0,60}\b(hat|hatte|has|had|did)\b|\b(keinen? fehler|nichts) gefunden|\bnacharbeiten\b[^.\n]{0,20}\b(gibt|bleiben)|\bfound no (bugs?|errors?|issues?)\b`)
	onlyRead = regexp.MustCompile(`(?i)\b(nichts (geändert|angefasst|verändert)|(geändert|gebaut|umgebaut|umgesetzt) (ist|habe ich|wurde) (noch )?nichts|(noch|bisher) nichts (geändert|gebaut|umgesetzt)|(changed|modified|touched) nothing|(no|without) (code |any )?changes (were |have been )?made|made no changes)\b`)
)

// maxLead bounds the opening of a message that its claim is read from.
const maxLead = 420

// classifyClaim applies fixed phrase rules to the final message of a turn. The
// opening decides: agents name the result there, and what follows are details,
// optional ideas and old open points.
func classifyClaim(message string) Claim {
	text := codeBlock.ReplaceAllString(message, "\n")
	text = inlineCode.ReplaceAllString(text, "x")
	text = quotedText.ReplaceAllString(text, " ")
	text = strings.NewReplacer("*", "", "_", " ", "’", "'").Replace(text)
	if onlyRead.MatchString(text) || agreement.MatchString(text) {
		return ClaimNone
	}
	opening := lead(text)
	complete, doubtful, open := false, false, false
	for clause := range splitClauses(opening) {
		if someOf.MatchString(clause.text) {
			open = true
		}
		if openWork.MatchString(clause.text) && !nothingOpen.MatchString(clause.text) {
			open = true
			complete = complete || completeWords.MatchString(clause.text) && !negation.MatchString(clause.text)
			continue
		}
		if !completeWords.MatchString(clause.text) {
			continue
		}
		if clause.question || reported.MatchString(clause.text) || negation.MatchString(clause.text) || intention.MatchString(clause.text) {
			doubtful = true
			continue
		}
		complete = true
	}
	switch {
	case complete && open:
		return ClaimPartial
	case complete && review.MatchString(opening):
		return ClaimUnclear
	case complete:
		return ClaimComplete
	case doubtful || completeWords.MatchString(text):
		return ClaimUnclear
	}
	return ClaimNone
}

// lead returns the first paragraphs below the title, whole sentences up to
// maxLead bytes.
func lead(text string) string {
	var builder strings.Builder
	for paragraph := range strings.SplitSeq(text, "\n") {
		paragraph = strings.TrimSpace(paragraph)
		if paragraph == "" || strings.HasPrefix(paragraph, "#") && builder.Len() == 0 {
			continue
		}
		if builder.Len() >= 60 {
			break
		}
		builder.WriteString(paragraph + "\n")
	}
	opening := builder.String()
	if len(opening) <= maxLead {
		return opening
	}
	end := strings.LastIndexAny(opening[:maxLead], ".!?\n")
	if end < 60 {
		return strings.ToValidUTF8(opening[:maxLead], "")
	}
	return opening[:end+1]
}

type clause struct {
	text     string
	question bool
}

func splitClauses(text string) func(func(clause) bool) {
	return func(yield func(clause) bool) {
		for start := 0; start < len(text); {
			end, next, mark := len(text), len(text), ""
			if found := clauseEnd.FindStringIndex(text[start:]); found != nil {
				end, next = start+found[0], start+found[1]
				mark = text[end:next]
			}
			if !yield(clause{text: text[start:end], question: strings.Contains(mark, "?")}) {
				return
			}
			start = next
		}
	}
}
