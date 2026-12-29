// Package lazyregexp compiles a package-level pattern when it is first used.
// Every agent hook is a process of its own, and most of them need none.
package lazyregexp

import (
	"regexp"
	"sync"
)

// Pattern is a regular expression that is compiled at its first use.
type Pattern struct {
	text string
	once sync.Once
	made *regexp.Regexp
}

// New keeps the text. The first use compiles it and panics if it is invalid.
func New(text string) *Pattern { return &Pattern{text: text} }

func (pattern *Pattern) get() *regexp.Regexp {
	pattern.once.Do(func() { pattern.made = regexp.MustCompile(pattern.text) })
	return pattern.made
}

// The methods are those of regexp.Regexp.

func (pattern *Pattern) MatchString(s string) bool { return pattern.get().MatchString(s) }

func (pattern *Pattern) FindStringSubmatch(s string) []string {
	return pattern.get().FindStringSubmatch(s)
}

func (pattern *Pattern) FindStringSubmatchIndex(s string) []int {
	return pattern.get().FindStringSubmatchIndex(s)
}

func (pattern *Pattern) FindAllString(s string, n int) []string {
	return pattern.get().FindAllString(s, n)
}

func (pattern *Pattern) FindAllStringSubmatch(s string, n int) [][]string {
	return pattern.get().FindAllStringSubmatch(s, n)
}

func (pattern *Pattern) FindSubmatch(b []byte) [][]byte { return pattern.get().FindSubmatch(b) }

func (pattern *Pattern) ReplaceAll(source, replacement []byte) []byte {
	return pattern.get().ReplaceAll(source, replacement)
}

func (pattern *Pattern) ReplaceAllString(source, replacement string) string {
	return pattern.get().ReplaceAllString(source, replacement)
}

func (pattern *Pattern) ReplaceAllStringFunc(source string, replace func(string) string) string {
	return pattern.get().ReplaceAllStringFunc(source, replace)
}

func (pattern *Pattern) FindAllStringIndex(s string, n int) [][]int {
	return pattern.get().FindAllStringIndex(s, n)
}

func (pattern *Pattern) FindAllStringSubmatchIndex(s string, n int) [][]int {
	return pattern.get().FindAllStringSubmatchIndex(s, n)
}
