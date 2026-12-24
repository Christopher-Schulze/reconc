package sessionscan

import (
	"regexp"
	"sync"
)

// lazyPattern compiles a pattern on its first use. Every hook starts this
// program, and none of them scans sessions.
func lazyPattern(text string) func() *regexp.Regexp {
	return sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(text) })
}
