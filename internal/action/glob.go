package action

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/bmatcuk/doublestar/v4"
)

const (
	compiledGlobBranchOverhead = 16
	globWorkPerState           = uint64(4)
	maxGlobMatchWork           = uint64(MaxJSONStringBytes) * globWorkPerState
	evaluationGlobPollInterval = uint8(64)
	maxGlobPrograms            = 1024
	maxGlobExpansionStates     = 16 * maxGlobPrograms
	maxGlobGroupAlternatives   = maxGlobPrograms
)

type globTokenKind uint8

const (
	globLiteral globTokenKind = iota
	globQuestion
	globStar
	globDirectories
	globRemainder
	globCharacterClass
)

type globRange struct {
	low  rune
	high rune
}

type globClass struct {
	negated  bool
	literals []rune
	ranges   []globRange
}

type globToken struct {
	kind     globTokenKind
	rawStart int
	literal  rune
	class    globClass
	joined   globJoined
}

// globJoined is what a star becomes together with the alternative behind it, such as
// a globstar in **{/,a}. That counts only when a match comes back to the star after
// it reached the group. next is the token behind the globstar.
type globJoined struct {
	kind  globTokenKind
	group int
	next  int
}

// globProgram is one choice of alternatives. zero tells for every token whether the
// pattern from there on matches nothing at all.
type globProgram struct {
	pattern string
	tokens  []globToken
	zero    []bool
	groups  []globGroup
}

// globGroup is the token where a brace group began. Until a match has come that
// far, doublestar has not chosen an alternative: the rest of a name that ends there
// is compared with the whole group, and before it nothing but the name counts.
type globGroup struct {
	token int
	zero  bool
}

// globExpansion is a pattern whose first groups are replaced by alternatives.
// groups holds for the start of each whether the pattern from there on matched
// nothing before.
type globExpansion struct {
	pattern       string
	groups        map[int]bool
	starOverrides map[int]globStarShape
	key           string
}

type globStarShape struct {
	kind  globTokenKind
	width int
}

func compileGlob(pattern string) (*CompiledGlob, error) {
	if !utf8.ValidString(pattern) || len(pattern) > MaxPatternBytes || !ValidGlob(pattern) {
		return nil, fmt.Errorf("glob requires a valid pattern of at most %d UTF-8 bytes", MaxPatternBytes)
	}
	expanded, err := expandGlobAlternatives(pattern)
	if err != nil {
		return nil, err
	}
	if len(expanded) > maxGlobPrograms {
		return nil, fmt.Errorf("compiled glob exceeds the %d-program limit", maxGlobPrograms)
	}
	programs := make([]globProgram, 0, len(expanded))
	logicalBytes := len(pattern)
	for _, candidate := range expanded {
		program, programBytes, compileErr := compileGlobProgram(candidate)
		if compileErr != nil {
			return nil, compileErr
		}
		logicalBytes += programBytes
		if logicalBytes > MaxCompiledPlanBytes {
			return nil, fmt.Errorf("compiled glob requires %d logical bytes; maximum action plan size is %d", logicalBytes, MaxCompiledPlanBytes)
		}
		programs = append(programs, program)
	}
	return &CompiledGlob{
		pattern: pattern, programs: programs, logicalBytes: logicalBytes,
		workLimit: maxGlobMatchWork,
	}, nil
}

// ValidGlob reports whether a pattern has doublestar syntax and closes no brace
// that it did not open. doublestar reads such a brace as a letter. In a policy it
// is a slip that would leave a rule without effect, so it has to be escaped.
func ValidGlob(pattern string) bool {
	if !doublestar.ValidatePattern(pattern) {
		return false
	}
	depth := 0
	for index := 0; index < len(pattern); index++ {
		switch pattern[index] {
		case '\\':
			index++
		case '[':
			index = GlobClassEnd(pattern, index)
		case '{':
			depth++
		case '}':
			if depth--; depth < 0 {
				return false
			}
		}
	}
	return true
}

// GlobClassEnd returns the bracket that closes the character class at start. A
// bracket right at the beginning of a class belongs to it. A class without an end
// reaches to the end of the pattern.
func GlobClassEnd(pattern string, start int) int {
	index := start + 1
	if index < len(pattern) && (pattern[index] == '!' || pattern[index] == '^') {
		index++
	}
	if index < len(pattern) && pattern[index] == ']' {
		index++
	}
	for ; index < len(pattern) && pattern[index] != ']'; index++ {
		if pattern[index] == '\\' {
			index++
		}
	}
	return min(index, len(pattern))
}

// CompileGlob builds an immutable glob program from validated doublestar
// syntax. The returned matcher is safe for concurrent read-only Match calls.
// Callers should compile policy-owned patterns once and retain the program
// rather than reparsing the same pattern for every candidate value.
func CompileGlob(pattern string) (*CompiledGlob, error) {
	return compileGlob(pattern)
}

// LogicalBytes reports the bounded admission cost of the immutable matcher
// program. It lets higher-level plans cap aggregate compiled matcher memory
// without exposing the program's internal token layout.
func (g *CompiledGlob) LogicalBytes() int {
	if g == nil {
		return 0
	}
	return g.logicalBytes
}

func expandGlobAlternatives(pattern string) ([]globExpansion, error) {
	programs, withinLimit := countGlobExpansionPrograms(pattern, maxGlobPrograms)
	if !withinLimit {
		return nil, fmt.Errorf("compiled glob exceeds the %d-program brace-expansion limit", maxGlobPrograms)
	}
	initial := globExpansion{
		pattern: pattern, groups: map[int]bool{}, starOverrides: map[int]globStarShape{},
	}
	refreshGlobExpansionKey(&initial)
	queue := make([]globExpansion, 1, min(maxGlobExpansionStates, programs*2))
	queue[0] = initial
	seen := make(map[string]bool, min(maxGlobExpansionStates, programs*2))
	seen[initial.key] = true
	logicalBytes := globBranchCost(initial)
	finished := make([]globExpansion, 0, programs)
	for index := 0; index < len(queue); index++ {
		candidate := queue[index]
		open, close, found := firstGlobAlternative(candidate.pattern)
		if !found {
			if len(finished) >= maxGlobPrograms {
				return nil, fmt.Errorf("compiled glob exceeds the %d-program limit", maxGlobPrograms)
			}
			finished = append(finished, candidate)
			continue
		}
		logicalBytes -= globBranchCost(candidate)
		captureGlobPrefixState(&candidate, open)
		alternatives := splitGlobAlternatives(candidate.pattern[open+1 : close])
		if len(alternatives) > maxGlobGroupAlternatives {
			return nil, fmt.Errorf("compiled glob brace group exceeds the %d-alternative limit", maxGlobGroupAlternatives)
		}
		for _, alternative := range alternatives {
			expanded := replaceGlobAlternative(candidate, open, close, alternative)
			key := expanded.key
			if seen[key] {
				continue
			}
			if len(seen) >= maxGlobExpansionStates {
				return nil, fmt.Errorf("compiled glob exceeds the %d-state expansion limit", maxGlobExpansionStates)
			}
			seen[key] = true
			logicalBytes += globBranchCost(expanded)
			if logicalBytes > MaxCompiledPlanBytes {
				return nil, fmt.Errorf("compiled glob alternatives exceed the %d-byte action plan admission limit", MaxCompiledPlanBytes)
			}
			queue = append(queue, expanded)
		}
	}
	sort.Slice(finished, func(i, j int) bool { return finished[i].key < finished[j].key })
	return finished, nil
}

func countGlobExpansionPrograms(pattern string, limit int) (int, bool) {
	if limit < 1 {
		return 0, false
	}
	count := 1
	remaining := pattern
	for {
		open, close, found := firstGlobAlternative(remaining)
		if !found {
			return count, true
		}
		alternatives := splitGlobAlternatives(remaining[open+1 : close])
		if len(alternatives) > maxGlobGroupAlternatives {
			return 0, false
		}
		groupCount := 0
		for _, alternative := range alternatives {
			alternativeCount, withinLimit := countGlobExpansionPrograms(alternative, limit-groupCount)
			if !withinLimit || alternativeCount > limit-groupCount {
				return 0, false
			}
			groupCount += alternativeCount
		}
		if groupCount == 0 || count > limit/groupCount {
			return 0, false
		}
		count *= groupCount
		remaining = remaining[close+1:]
	}
}

func captureGlobPrefixState(candidate *globExpansion, open int) {
	fixGlobStars(candidate, open)
	if _, present := candidate.groups[open]; !present {
		candidate.groups[open] = doublestar.MatchUnvalidated(candidate.pattern[open:], "")
	}
	refreshGlobExpansionKey(candidate)
}

func replaceGlobAlternative(candidate globExpansion, open int, close int, alternative string) globExpansion {
	out := globExpansion{
		pattern:       candidate.pattern[:open] + alternative + candidate.pattern[close+1:],
		groups:        maps.Clone(candidate.groups),
		starOverrides: maps.Clone(candidate.starOverrides),
	}
	refreshGlobExpansionKey(&out)
	return out
}

// fixGlobStars keeps what the stars before a group mean. An alternative that
// follows them cannot turn them into a globstar.
func fixGlobStars(candidate *globExpansion, through int) {
	pattern := candidate.pattern
	startOfSegment := true
	for index := 0; index < through; {
		switch pattern[index] {
		case '*':
			if shape, present := candidate.starOverrides[index]; present {
				index += shape.width
				startOfSegment = shape.kind == globDirectories
				continue
			}
			shape := globStarAt(pattern, index, startOfSegment)
			candidate.starOverrides[index] = shape
			index += shape.width
			startOfSegment = shape.kind == globDirectories
		case '[':
			_, next, _ := compileGlobClass(pattern, index)
			index = next
			startOfSegment = false
		case '\\':
			character, width := utf8.DecodeRuneInString(pattern[index+1:])
			index += width + 1
			startOfSegment = character == '/'
		default:
			character, width := utf8.DecodeRuneInString(pattern[index:])
			index += width
			startOfSegment = character == '/'
		}
	}
}

func globStarAt(pattern string, index int, startOfSegment bool) globStarShape {
	rest := pattern[index:]
	switch {
	case !strings.HasPrefix(rest, "**"):
		return globStarShape{kind: globStar, width: 1}
	case startOfSegment && len(rest) == 2:
		return globStarShape{kind: globRemainder, width: 2}
	case startOfSegment && rest[2] == '/':
		return globStarShape{kind: globDirectories, width: 3}
	}
	return globStarShape{kind: globStar, width: 2}
}

func refreshGlobExpansionKey(candidate *globExpansion) {
	candidate.key = buildGlobExpansionKey(*candidate)
}

func buildGlobExpansionKey(candidate globExpansion) string {
	var key strings.Builder
	key.WriteString(candidate.pattern)
	key.WriteByte(0)
	for _, position := range slices.Sorted(maps.Keys(candidate.groups)) {
		key.WriteString(strconv.Itoa(position))
		if candidate.groups[position] {
			key.WriteString(":1;")
		} else {
			key.WriteString(":0;")
		}
	}
	key.WriteByte(0)
	for _, position := range slices.Sorted(maps.Keys(candidate.starOverrides)) {
		shape := candidate.starOverrides[position]
		key.WriteString(strconv.Itoa(position))
		key.WriteByte(':')
		key.WriteString(strconv.Itoa(int(shape.kind)))
		key.WriteByte(':')
		key.WriteString(strconv.Itoa(shape.width))
		key.WriteByte(';')
	}
	return key.String()
}

func firstGlobAlternative(pattern string) (int, int, bool) {
	open, depth := 0, 0
	for index := 0; index < len(pattern); index++ {
		switch pattern[index] {
		case '\\':
			index++
		case '[':
			index = GlobClassEnd(pattern, index)
		case '{':
			if depth == 0 {
				open = index
			}
			depth++
		case '}':
			if depth--; depth == 0 {
				return open, index, true
			}
		}
	}
	return 0, 0, false
}

func splitGlobAlternatives(body string) []string {
	parts := make([]string, 0, 2)
	start := 0
	depth := 0
	for index := 0; index < len(body); index++ {
		switch body[index] {
		case '\\':
			index++
		case '[':
			index = GlobClassEnd(body, index)
		case '{':
			depth++
		case '}':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, body[start:index])
				start = index + 1
			}
		}
	}
	return append(parts, body[start:])
}

func compileGlobProgram(expansion globExpansion) (globProgram, int, error) {
	pattern := expansion.pattern
	tokens := make([]globToken, 0, len(pattern))
	logicalBytes := len(pattern) + len(expansion.groups)*16
	startOfSegment := true
	for index := 0; index < len(pattern); {
		rawStart := index
		switch pattern[index] {
		case '*':
			shape, present := expansion.starOverrides[index]
			if !present {
				shape = globStarAt(pattern, index, startOfSegment)
			}
			tokens = append(tokens, globToken{kind: shape.kind, rawStart: rawStart})
			index += shape.width
			startOfSegment = shape.kind == globDirectories
		case '?':
			tokens = append(tokens, globToken{kind: globQuestion, rawStart: rawStart})
			index++
			startOfSegment = false
		case '[':
			class, next, err := compileGlobClass(pattern, index)
			if err != nil {
				return globProgram{}, 0, err
			}
			tokens = append(tokens, globToken{kind: globCharacterClass, rawStart: rawStart, class: class})
			logicalBytes += len(class.literals)*4 + len(class.ranges)*8
			index = next
			startOfSegment = false
		case '\\':
			character, width := utf8.DecodeRuneInString(pattern[index+1:])
			tokens = append(tokens, globToken{kind: globLiteral, rawStart: rawStart, literal: character})
			index += width + 1
			startOfSegment = character == '/'
		default:
			character, width := utf8.DecodeRuneInString(pattern[index:])
			tokens = append(tokens, globToken{kind: globLiteral, rawStart: rawStart, literal: character})
			index += width
			startOfSegment = character == '/'
		}
	}
	logicalBytes += len(tokens) * 32
	starts := make([]int, 0, len(tokens)+1)
	zero := make([]bool, len(tokens)+1)
	for index, token := range tokens {
		starts = append(starts, token.rawStart)
		zero[index] = doublestar.MatchUnvalidated(pattern[token.rawStart:], "")
	}
	starts = append(starts, len(pattern))
	zero[len(tokens)] = true
	logicalBytes += len(zero)
	groups := make([]globGroup, 0, len(expansion.groups))
	for _, position := range slices.Sorted(maps.Keys(expansion.groups)) {
		token, found := slices.BinarySearch(starts, position)
		if !found {
			return globProgram{}, 0, fmt.Errorf("glob brace group starts inside of a token")
		}
		groups = append(groups, globGroup{token: token, zero: expansion.groups[position]})
	}
	for position := range expansion.starOverrides {
		shape := globStarAt(pattern, position, position == 0 || pattern[position-1] == '/')
		if shape.kind == globStar {
			continue
		}
		token, _ := slices.BinarySearch(starts, position)
		next, found := slices.BinarySearch(starts, position+shape.width)
		if !found {
			return globProgram{}, 0, fmt.Errorf("globstar ends inside of a token")
		}
		if tokens[token].kind == shape.kind {
			continue
		}
		joined := globJoined{kind: shape.kind, next: next}
		for _, group := range groups {
			if starts[group.token] <= position+2 {
				joined.group = group.token
			}
		}
		tokens[token].joined = joined
	}
	return globProgram{pattern: pattern, tokens: tokens, zero: zero, groups: groups}, logicalBytes, nil
}

func compileGlobClass(pattern string, start int) (globClass, int, error) {
	index := start + 1
	negated := false
	if pattern[index] == '!' || pattern[index] == '^' {
		negated = true
		index++
	}
	ranges := make([]globRange, 0, 4)
	literals := make([]rune, 0, 4)
	if index < len(pattern) && pattern[index] == ']' {
		literals = append(literals, ']')
		index++
	}
	last := utf8.MaxRune
	for index < len(pattern) && pattern[index] != ']' {
		character, width := utf8.DecodeRuneInString(pattern[index:])
		index += width
		if last < utf8.MaxRune && character == '-' && index < len(pattern) && pattern[index] != ']' {
			if pattern[index] == '\\' {
				index++
			}
			upper, upperWidth := utf8.DecodeRuneInString(pattern[index:])
			index += upperWidth
			if last <= upper {
				ranges = append(ranges, globRange{low: last, high: upper})
			}
			last = utf8.MaxRune
			continue
		}
		if character == '\\' {
			character, width = utf8.DecodeRuneInString(pattern[index:])
			index += width
		}
		literals = append(literals, character)
		last = character
	}
	if index >= len(pattern) || pattern[index] != ']' {
		return globClass{}, 0, fmt.Errorf("glob character class is not closed")
	}
	return globClass{negated: negated, literals: literals, ranges: ranges}, index + 1, nil
}

// Match evaluates value within a deterministic work budget. Complete is false
// only when the shared budget across brace-expanded programs is exhausted;
// callers must treat that result as indeterminate rather than as a non-match.
func (g *CompiledGlob) Match(value string) (matched bool, complete bool) {
	if g == nil {
		return false, true
	}
	return g.matchWithLimit(value, g.matchWorkLimit(len(value)))
}

func (g *CompiledGlob) matchWithControl(
	value string,
	control *evaluationControl,
) (bool, bool, ReasonCode) {
	if g == nil {
		return false, true, ""
	}
	return g.matchWithWork(value, g.matchWorkLimit(len(value)), control)
}

func (g *CompiledGlob) matchWithLimit(value string, limit uint64) (bool, bool) {
	matched, complete, _ := g.matchWithWork(value, limit, nil)
	return matched, complete
}

func (g *CompiledGlob) matchWithWork(
	value string,
	limit uint64,
	control *evaluationControl,
) (bool, bool, ReasonCode) {
	work := globMatchWork{remaining: limit, control: control}
	for index := range g.programs {
		if reason := control.stopReason(); reason != "" {
			return false, false, reason
		}
		matched, complete := g.programs[index].match(value, &work)
		if !complete {
			return false, false, work.stopped
		}
		if matched {
			if reason := control.stopReason(); reason != "" {
				return false, false, reason
			}
			return true, true, ""
		}
	}
	if reason := control.stopReason(); reason != "" {
		return false, false, reason
	}
	return false, true, ""
}

func (g *CompiledGlob) matchWorkLimit(valueBytes int) uint64 {
	if g == nil || valueBytes < 0 || g.workLimit == 0 {
		return 0
	}
	total := uint64(0)
	for index := range g.programs {
		states := uint64(valueBytes) + uint64(len(g.programs[index].tokens)) + 1
		if states > g.workLimit/globWorkPerState {
			return g.workLimit
		}
		programWork := states * globWorkPerState
		if programWork >= g.workLimit-total {
			return g.workLimit
		}
		total += programWork
	}
	return total
}

type globMatchWork struct {
	remaining uint64
	control   *evaluationControl
	untilPoll uint8
	stopped   ReasonCode
}

func (w *globMatchWork) take() bool {
	if w == nil || w.remaining == 0 {
		return false
	}
	if w.control != nil && w.untilPoll == 0 {
		if reason := w.control.stopReason(); reason != "" {
			w.stopped = reason
			return false
		}
		w.untilPoll = evaluationGlobPollInterval
	}
	if w.untilPoll > 0 {
		w.untilPoll--
	}
	w.remaining--
	return true
}

func (p globProgram) match(value string, work *globMatchWork) (bool, bool) {
	patternIndex := 0
	nameIndex := 0
	directoryPatternBacktrack := -1
	directoryNameBacktrack := -1
	starPatternBacktrack := -1
	starNameBacktrack := -1
	// reached is the last token that was compared with a part of the name.
	reached := -1

match:
	for nameIndex < len(value) {
		if !work.take() {
			return false, false
		}
		reached = max(reached, patternIndex)
		if patternIndex < len(p.tokens) {
			token := &p.tokens[patternIndex]
			kind, next := token.kind, patternIndex+1
			if token.joined.next > 0 && reached >= token.joined.group {
				kind, next = token.joined.kind, token.joined.next
			}
			switch kind {
			case globRemainder:
				return true, true
			case globDirectories:
				patternIndex = next
				directoryPatternBacktrack = patternIndex
				directoryNameBacktrack = nameIndex
				starPatternBacktrack = -1
				starNameBacktrack = -1
				continue
			case globStar:
				patternIndex++
				starPatternBacktrack = patternIndex
				starNameBacktrack = nameIndex
				continue
			case globQuestion:
				character, width := utf8.DecodeRuneInString(value[nameIndex:])
				if character != '/' {
					patternIndex++
					nameIndex += width
					continue
				}
			case globCharacterClass:
				character, width := utf8.DecodeRuneInString(value[nameIndex:])
				if token.class.match(character) {
					patternIndex++
					nameIndex += width
					continue
				}
			case globLiteral:
				character, width := utf8.DecodeRuneInString(value[nameIndex:])
				if token.literal == character {
					patternIndex++
					nameIndex += width
					continue
				}
			}
		}

		if starPatternBacktrack >= 0 {
			character, width := utf8.DecodeRuneInString(value[starNameBacktrack:])
			if character != '/' {
				starNameBacktrack += width
				patternIndex = starPatternBacktrack
				nameIndex = starNameBacktrack
				continue
			}
		}

		if directoryPatternBacktrack >= 0 {
			nameIndex = directoryNameBacktrack
			for nameIndex < len(value) {
				if !work.take() {
					return false, false
				}
				character, width := utf8.DecodeRuneInString(value[nameIndex:])
				nameIndex += width
				if character == '/' {
					directoryNameBacktrack = nameIndex
					patternIndex = directoryPatternBacktrack
					continue match
				}
			}
		}
		return false, true
	}
	if !work.take() {
		return false, false
	}
	return p.zeroLength(patternIndex, reached), true
}

// zeroLength reports whether the pattern from a token on matches nothing, for a
// match that came as far as reached.
func (p globProgram) zeroLength(tokenIndex, reached int) bool {
	for _, group := range p.groups {
		if group.token > reached {
			return tokenIndex == group.token && group.zero
		}
	}
	return p.zero[tokenIndex]
}

func (c globClass) match(character rune) bool {
	matched := false
	for _, literal := range c.literals {
		if literal == character {
			matched = true
			break
		}
	}
	if !matched {
		for _, item := range c.ranges {
			if item.low <= character && character <= item.high {
				matched = true
				break
			}
		}
	}
	return matched != c.negated
}

func (g *CompiledGlob) clone() *CompiledGlob {
	if g == nil {
		return nil
	}
	out := &CompiledGlob{
		pattern: g.pattern, logicalBytes: g.logicalBytes, workLimit: g.workLimit,
		programs: make([]globProgram, len(g.programs)),
	}
	for index := range g.programs {
		out.programs[index] = globProgram{
			pattern: g.programs[index].pattern,
			tokens:  make([]globToken, len(g.programs[index].tokens)),
			zero:    slices.Clone(g.programs[index].zero),
			groups:  slices.Clone(g.programs[index].groups),
		}
		copy(out.programs[index].tokens, g.programs[index].tokens)
		for tokenIndex := range out.programs[index].tokens {
			class := &out.programs[index].tokens[tokenIndex].class
			class.literals = append([]rune(nil), class.literals...)
			class.ranges = append([]globRange(nil), class.ranges...)
		}
	}
	return out
}

func globBranchCost(candidate globExpansion) int {
	return len(candidate.pattern) + compiledGlobBranchOverhead + len(candidate.groups)*16 + len(candidate.starOverrides)*16
}
