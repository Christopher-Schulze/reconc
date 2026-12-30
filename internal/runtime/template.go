package runtime

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/bmatcuk/doublestar/v4"
	"reconc.dev/reconc/internal/action"
	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/templates"
)

// Template variables let when_paths patterns CAPTURE path segments
// that get substituted into other rule fields (required_files paths,
// evidence file paths, commands, claims). This is the W25 feature
// that makes evidence rules scale across tasks/modules without
// enumerating every value.
//
// Pattern syntax:
//
//	docs/todo/{task_id}.md          {task_id} captures one segment
//	src/{module}/main.go            {module} captures one segment
//	**/{leaf}                       {leaf} captures the trailing segment
//
// Restrictions for v1:
//   - {var} captures a SINGLE path segment (no slashes); exactly the
//     same scope as `*` in glob terms
//   - Variable names match [A-Za-z_][A-Za-z0-9_]*
//   - Each variable may appear AT MOST once in a pattern (no
//     back-references; if you need the same segment twice, repeat
//     yourself rather than introduce capture-binding semantics)
//
// Multi-segment captures (`{var:**}` syntax) are deferred to a future
// version; the design is forward-compatible.

// HasTemplateVars reports whether pattern contains any {var}
// placeholders. Used by the evaluator to skip the template-matching
// path entirely when no captures are needed (fast path for the
// non-templated majority of rules).
func HasTemplateVars(pattern string) bool {
	variables, err := templates.Variables(pattern)
	return err == nil && len(variables) > 0
}

// PatternHasAnyTemplateVar reports whether ANY pattern in the slice
// contains a template variable.
func PatternHasAnyTemplateVar(patterns []string) bool {
	for _, p := range patterns {
		if HasTemplateVars(p) {
			return true
		}
	}
	return false
}

type templateBoundPart struct {
	literal  string
	variable string
}

// compiledTemplateMatcher owns all immutable work needed to evaluate one
// when_paths pattern. The masked glob gates candidates before the capture
// regex runs; boundParts rebuild the captured literal form without reparsing
// the template source.
type compiledTemplateMatcher struct {
	pattern    string
	hasVars    bool
	literal    CompiledPathMatcher
	literalErr error
	masked     CompiledPathMatcher
	maskedErr  error
	regex      *regexp.Regexp
	regexErr   error
	names      []string
	boundParts []templateBoundPart
}

func compileTemplateMatcher(pattern string) compiledTemplateMatcher {
	trimmed := pathidentity.CanonicalSpelling(strings.TrimSpace(pattern))
	variables, scanErr := templates.Variables(trimmed)
	matcher := compiledTemplateMatcher{pattern: pattern, hasVars: len(variables) > 0}
	if scanErr != nil {
		matcher.literalErr = scanErr
		matcher.regexErr = scanErr
		return matcher
	}
	if !matcher.hasVars {
		matcher.literal, matcher.literalErr = CompilePathMatcher(pattern)
		return matcher
	}
	// A variable captures at least one character, so "TASK-{id}.md" does not
	// match "TASK-.md".
	maskedPattern, err := templates.MaskVariables(trimmed, "?*")
	if err != nil {
		matcher.maskedErr = err
		matcher.regexErr = err
		return matcher
	}
	matcher.masked, matcher.maskedErr = CompilePathMatcher(maskedPattern)
	matcher.regex, matcher.names, matcher.regexErr = compileTemplatePattern(trimmed)
	matcher.boundParts = compileTemplateBoundParts(trimmed, variables)
	return matcher
}

func compileTemplateBoundParts(pattern string, variables []templates.Variable) []templateBoundPart {
	parts := make([]templateBoundPart, 0, len(variables)*2+1)
	start := 0
	for _, variable := range variables {
		if variable.Start > start {
			parts = append(parts, templateBoundPart{literal: pattern[start:variable.Start]})
		}
		parts = append(parts, templateBoundPart{variable: variable.Name})
		start = variable.End
	}
	if start < len(pattern) {
		parts = append(parts, templateBoundPart{literal: pattern[start:]})
	}
	return parts
}

func (m compiledTemplateMatcher) match(path string) (map[string]string, bool, error) {
	if !m.hasVars {
		if m.literalErr != nil {
			return nil, false, m.literalErr
		}
		return nil, m.literal.Match(path), nil
	}
	path = filepath.ToSlash(path)
	if m.maskedErr != nil {
		return nil, false, m.maskedErr
	}
	if !m.masked.Match(path) {
		return nil, false, nil
	}
	if m.regexErr != nil {
		return nil, false, m.regexErr
	}
	match := m.regex.FindStringSubmatch(path)
	if match == nil {
		return nil, false, fmt.Errorf("template matcher diverged from validated glob semantics for pattern %q", m.pattern)
	}
	captures := make(map[string]string, len(m.names))
	for index, name := range m.names {
		captures[name] = match[index+1]
	}
	var boundBuilder strings.Builder
	for _, part := range m.boundParts {
		if part.variable == "" {
			boundBuilder.WriteString(part.literal)
			continue
		}
		boundBuilder.WriteString(escapeGlobLiteral(captures[part.variable]))
	}
	// The bound pattern holds captured names, whose spaces count.
	boundOK, err := doublestar.Match(boundBuilder.String(), path)
	if err != nil {
		return nil, false, err
	}
	if !boundOK {
		return nil, false, fmt.Errorf("template captures diverged from validated glob semantics for pattern %q", m.pattern)
	}
	return captures, true, nil
}

type runtimeTemplateMatchers struct {
	byPattern map[string]compiledTemplateMatcher
}

func compileRuntimeTemplateMatchers(rules []policy.Rule) (*runtimeTemplateMatchers, error) {
	patterns := make(map[string]struct{})
	for index := range rules {
		rule := &rules[index]
		if !ruleUsesTemplateContexts(rule.Kind) {
			continue
		}
		if rule.Kind == policy.KindCoupleChange {
			for _, pattern := range rule.Paths {
				patterns[pattern] = struct{}{}
			}
		}
		for _, pattern := range rule.WhenPaths {
			patterns[pattern] = struct{}{}
		}
	}
	ordered := make([]string, 0, len(patterns))
	for pattern := range patterns {
		ordered = append(ordered, pattern)
	}
	sort.Strings(ordered)
	compiled := make(map[string]compiledTemplateMatcher, len(ordered))
	for _, pattern := range ordered {
		compiled[pattern] = compileTemplateMatcher(pattern)
	}
	return &runtimeTemplateMatchers{byPattern: compiled}, nil
}

func ruleUsesTemplateContexts(kind policy.Kind) bool {
	switch kind {
	case policy.KindRequireFreshFile, policy.KindRequireEvidence, policy.KindRequireScript,
		policy.KindAllOf, policy.KindAnyOf, policy.KindNot, policy.KindCoupleChange:
		return true
	default:
		return false
	}
}

func (m *runtimeTemplateMatchers) match(pattern, path string) (map[string]string, bool, error) {
	if m == nil {
		return MatchTemplate(pattern, path)
	}
	matcher, ok := m.byPattern[pattern]
	if !ok {
		return nil, false, fmt.Errorf("runtime template pattern %q is not part of the immutable plan", pattern)
	}
	return matcher.match(path)
}

func matchTemplateWithMatchers(matchers *runtimeTemplateMatchers, pattern, path string) (map[string]string, bool, error) {
	if matchers == nil {
		return MatchTemplate(pattern, path)
	}
	return matchers.match(pattern, path)
}

// MatchTemplate matches path against pattern, returning the captured
// variables on success.
//
//   - If pattern has NO template vars, returns (nil, ok, err) where ok
//     is the result of regular MatchPath.
//   - If pattern HAS template vars, compiles to a regex with named
//     groups, matches, and returns (captures, true, nil) on hit. Runtime
//     plans retain that compiled state; this standalone helper creates an
//     matcher for dynamic callers and keeps it for the next path.
//
// Captures map names to captured values; nil on a non-template pattern.
func MatchTemplate(pattern, path string) (map[string]string, bool, error) {
	return dynamicMatcher(pattern).match(path)
}

// maxDynamicMatchers bounds the patterns that a long-lived process keeps.
const maxDynamicMatchers = 1024

var (
	dynamicMatchers     sync.Map
	dynamicMatcherCount atomic.Int64
)

// dynamicMatcher compiles a pattern once. Callers ask for the same few patterns
// with every changed path.
func dynamicMatcher(pattern string) *compiledTemplateMatcher {
	if known, ok := dynamicMatchers.Load(pattern); ok {
		return known.(*compiledTemplateMatcher)
	}
	made := compileTemplateMatcher(pattern)
	if dynamicMatcherCount.Load() < maxDynamicMatchers {
		if _, known := dynamicMatchers.LoadOrStore(pattern, &made); !known {
			dynamicMatcherCount.Add(1)
		}
	}
	return &made
}

// MatchTemplateAny tries each pattern in order. Returns the first hit
// with its captures + the matched pattern string.
func MatchTemplateAny(patterns []string, path string) (matched string, captures map[string]string, ok bool, err error) {
	for _, pat := range patterns {
		caps, hit, err := MatchTemplate(pat, path)
		if err != nil {
			return "", nil, false, err
		}
		if hit {
			return pat, caps, true, nil
		}
	}
	return "", nil, false, nil
}

// SubstituteTemplate replaces every {var} in s with captures[var].
// If a referenced variable is not in captures, the placeholder is
// left intact and an error is returned (so callers can surface the
// configuration mistake clearly).
func SubstituteTemplate(s string, captures map[string]string) (string, error) {
	return templates.SubstituteText(s, captures)
}

// substituteTemplateGlobLiteral binds captures into a glob while escaping
// path-segment metacharacters. Owner-aware couple_change matching must treat a
// captured directory name as data, never as additional glob syntax.
func substituteTemplateGlobLiteral(s string, captures map[string]string) (string, error) {
	variables, err := templates.Variables(s)
	if err != nil {
		return "", err
	}
	if len(variables) == 0 {
		return s, nil
	}
	var builder strings.Builder
	last := 0
	for _, variable := range variables {
		builder.WriteString(s[last:variable.Start])
		value, ok := captures[variable.Name]
		if !ok {
			return "", fmt.Errorf("unresolved template variables: %s", variable.Name)
		}
		builder.WriteString(escapeGlobLiteral(value))
		last = variable.End
	}
	builder.WriteString(s[last:])
	return builder.String(), nil
}

// SubstituteTemplateInList applies SubstituteTemplate to every entry
// in a string slice. Returns a new slice; original is untouched.
func SubstituteTemplateInList(items []string, captures map[string]string) ([]string, error) {
	out := make([]string, len(items))
	for i, s := range items {
		sub, err := SubstituteTemplate(s, captures)
		if err != nil {
			return nil, err
		}
		out[i] = sub
	}
	return out, nil
}

// compileTemplatePattern translates the same glob grammar validated by
// doublestar into a capture regex. MatchTemplate also checks the masked and
// capture-bound forms with MatchPath, so this translator can never silently
// broaden a security-relevant match.
func compileTemplatePattern(pattern string) (*regexp.Regexp, []string, error) {
	pattern = strings.TrimSpace(pattern)
	names := []string{}
	seen := map[string]struct{}{}
	var buf strings.Builder
	buf.WriteString("(?s)^")
	if err := appendTemplateGlobRegex(&buf, pattern, true, &names, seen); err != nil {
		return nil, nil, fmt.Errorf("compile template pattern %q: %w", pattern, err)
	}
	buf.WriteString("$")
	re, err := regexp.Compile(buf.String())
	if err != nil {
		return nil, nil, fmt.Errorf("compile template pattern %q: %w", pattern, err)
	}
	return re, names, nil
}

// startsSegment is true if the pattern stands at the start of a path segment. Only
// there two stars are a globstar.
func appendTemplateGlobRegex(buf *strings.Builder, pattern string, startsSegment bool, names *[]string, seen map[string]struct{}) error {
	variables, err := templates.Variables(pattern)
	if err != nil {
		return err
	}
	byStart := make(map[int]templates.Variable, len(variables))
	for _, variable := range variables {
		byStart[variable.Start] = variable
	}
	for i := 0; i < len(pattern); {
		if variable, ok := byStart[i]; ok {
			name := variable.Name
			if _, duplicate := seen[name]; duplicate {
				return fmt.Errorf("template variable %q appears twice", name)
			}
			seen[name] = struct{}{}
			*names = append(*names, name)
			buf.WriteString("([^/]+)")
			i = variable.End
			continue
		}

		switch pattern[i] {
		case '/':
			switch {
			case strings.HasPrefix(pattern[i:], "/**/") && i+4 == len(pattern):
				buf.WriteString("(?:/(?:[^/]+/)*)?")
				i += 4
			case strings.HasPrefix(pattern[i:], "/**/"):
				buf.WriteString("/(?:[^/]+/)*")
				i += 4
			case strings.HasPrefix(pattern[i:], "/**") && i+3 == len(pattern):
				buf.WriteString("(?:/.*)?")
				i += 3
			default:
				buf.WriteByte('/')
				i++
			}
		case '*':
			switch {
			case strings.HasPrefix(pattern[i:], "**/") && i == 0 && startsSegment:
				buf.WriteString("(?:[^/]+/)*")
				i += 3
			case pattern == "**" && startsSegment:
				buf.WriteString(".*")
				i += 2
			case strings.HasPrefix(pattern[i:], "**"):
				buf.WriteString("[^/]*")
				i += 2
			default:
				buf.WriteString("[^/]*")
				i++
			}
		case '?':
			buf.WriteString("[^/]")
			i++
		case '[':
			class, next, err := templateCharacterClass(pattern, i)
			if err != nil {
				return err
			}
			buf.WriteString(class)
			i = next
		case '{':
			alternatives, next, err := templateAlternatives(pattern, i)
			if err != nil {
				return err
			}
			buf.WriteString("(?:")
			for index, alternative := range alternatives {
				if index > 0 {
					buf.WriteByte('|')
				}
				if err := appendTemplateGlobRegex(buf, alternative, i == 0 && startsSegment || i > 0 && pattern[i-1] == '/', names, seen); err != nil {
					return err
				}
			}
			buf.WriteByte(')')
			i = next
		case '\\':
			if i+1 >= len(pattern) {
				return fmt.Errorf("dangling escape")
			}
			_, size := utf8.DecodeRuneInString(pattern[i+1:])
			buf.WriteString(regexp.QuoteMeta(pattern[i+1 : i+1+size]))
			i += 1 + size
		default:
			_, size := utf8.DecodeRuneInString(pattern[i:])
			buf.WriteString(regexp.QuoteMeta(pattern[i : i+size]))
			i += size
		}
	}
	return nil
}

// templateCharacterClass writes a class with the code of every character, because
// some of them mean something else in a regular expression, such as [:digit:].
func templateCharacterClass(pattern string, start int) (string, int, error) {
	end := action.GlobClassEnd(pattern, start)
	if end == len(pattern) {
		return "", 0, fmt.Errorf("invalid character class")
	}
	content := pattern[start+1 : end]
	var class strings.Builder
	class.WriteByte('[')
	if content[0] == '!' || content[0] == '^' {
		class.WriteByte('^')
		content = content[1:]
	}
	next := func() rune {
		if len(content) > 1 && content[0] == '\\' {
			content = content[1:]
		}
		character, size := utf8.DecodeRuneInString(content)
		content = content[size:]
		return character
	}
	for first := true; content != ""; first = false {
		// A bracket at the start begins no range.
		bracket := first && content[0] == ']'
		low := next()
		fmt.Fprintf(&class, `\x{%x}`, low)
		if bracket || len(content) < 2 || content[0] != '-' {
			continue
		}
		content = content[1:]
		if high := next(); low <= high {
			fmt.Fprintf(&class, `-\x{%x}`, high)
		}
	}
	class.WriteByte(']')
	return class.String(), end + 1, nil
}

func templateAlternatives(pattern string, start int) ([]string, int, error) {
	depth := 0
	partStart := start + 1
	parts := []string{}
	for i := start + 1; i < len(pattern); i++ {
		switch pattern[i] {
		case '\\':
			i++
		case '[':
			i = action.GlobClassEnd(pattern, i)
		case '{':
			depth++
		case '}':
			if depth == 0 {
				parts = append(parts, pattern[partStart:i])
				return parts, i + 1, nil
			}
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, pattern[partStart:i])
				partStart = i + 1
			}
		}
	}
	return nil, 0, fmt.Errorf("unterminated alternative")
}

func escapeGlobLiteral(value string) string {
	var escaped strings.Builder
	for _, r := range value {
		if strings.ContainsRune(`*?[]{}\\`, r) {
			escaped.WriteByte('\\')
		}
		escaped.WriteRune(r)
	}
	return escaped.String()
}
