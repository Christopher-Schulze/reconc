package shellcommand

import (
	"path"
	"slices"
	"strings"
)

// Unwrap removes programs that only start another one.
func Unwrap(words []string) []string {
	for len(words) > 0 {
		switch name := path.Base(words[0]); {
		case name == "rtk" || name == "proxy" || name == "time" || name == "nice" || name == "caffeinate" || name == "npx" || name == "bunx" || name == "command":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				words = words[1:]
			}
		case name == "env":
			words = words[1:]
			for len(words) > 0 && (strings.Contains(words[0], "=") || strings.HasPrefix(words[0], "-")) {
				words = words[1:]
			}
		case name == "timeout" || name == "gtimeout":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				words = words[1:]
			}
			if len(words) > 0 {
				words = words[1:]
			}
		case name == "reconc" && len(words) > 1 && words[1] == "exec":
			separator := slices.Index(words, "--")
			if separator < 0 {
				return nil
			}
			words = words[separator+1:]
			if len(words) == 1 {
				words = strings.Fields(words[0])
			}
		case name == "uv" || name == "poetry" || name == "pdm" || name == "hatch" || name == "pipenv" || name == "bundle" || name == "pnpm" && len(words) > 1 && (words[1] == "exec" || words[1] == "dlx"):
			if len(words) < 3 || words[1] != "run" && words[1] != "exec" && words[1] != "dlx" {
				return words
			}
			words = words[2:]
		default:
			return words
		}
	}
	return words
}
