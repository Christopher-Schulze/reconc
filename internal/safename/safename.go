// Package safename validates user-selectable names that become filenames.
package safename

import (
	"fmt"
	"strings"
)

const MaxLength = 64

// Normalize trims and validates one portable lowercase kebab-case name.
func Normalize(kind, value string) (string, error) {
	name := strings.TrimSpace(value)
	if !valid(name) {
		return "", fmt.Errorf("%s name %q must match [a-z0-9][a-z0-9-]{0,%d}", kind, value, MaxLength-1)
	}
	return name, nil
}

// valid reports whether name matches [a-z0-9][a-z0-9-]{0,63}.
func valid(name string) bool {
	if name == "" || len(name) > MaxLength || name[0] == '-' {
		return false
	}
	for index := range len(name) {
		char := name[index]
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' {
			return false
		}
	}
	return true
}
