package runtime

import (
	"slices"
	"strings"
	"unicode/utf8"

	"reconc.dev/reconc/internal/action"
	"reconc.dev/reconc/internal/policy"
)

// triggerPatterns are the patterns of the writes that make a rule ask for
// something.
func triggerPatterns(rule *policy.Rule) []string {
	switch rule.Kind {
	case policy.KindCoupleChange, policy.KindRequireRead:
		return rule.Paths
	}
	return rule.WhenPaths
}

// samplePath returns a path that a glob matches, or "" where it finds none.
func samplePath(pattern string) string {
	sample, ok := sampleGlob(pattern)
	if matched, err := MatchPath(pattern, sample); !ok || err != nil || !matched {
		return ""
	}
	return sample
}

func sampleGlob(pattern string) (string, bool) {
	var sample strings.Builder
	for index := 0; index < len(pattern); {
		switch pattern[index] {
		case '\\':
			_, size := utf8.DecodeRuneInString(pattern[index+1:])
			sample.WriteString(pattern[index+1 : index+1+size])
			index += 1 + size
		case '*':
			for index < len(pattern) && pattern[index] == '*' {
				index++
			}
			sample.WriteByte('x')
		case '?':
			sample.WriteByte('x')
			index++
		case '[':
			end := action.GlobClassEnd(pattern, index)
			if end == len(pattern) {
				return "", false
			}
			class := pattern[index : end+1]
			// The letters of the class itself, and some for one that excludes.
			candidates := strings.Split(strings.Trim(class, "[]!^\\")+"xyz09_", "")
			at := slices.IndexFunc(candidates, func(one string) bool { matched, err := MatchPath(class, one); return err == nil && matched })
			if at < 0 {
				return "", false
			}
			sample.WriteString(candidates[at])
			index = end + 1
		case '{':
			alternatives, next, err := templateAlternatives(pattern, index)
			if err != nil {
				return "", false
			}
			inner, ok := sampleGlob(alternatives[0])
			if !ok {
				return "", false
			}
			sample.WriteString(inner)
			index = next
		default:
			sample.WriteByte(pattern[index])
			index++
		}
	}
	return sample.String(), true
}
