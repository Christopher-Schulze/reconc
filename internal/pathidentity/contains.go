package pathidentity

import (
	"path/filepath"
	"runtime"
	"strings"
)

// Contains reports whether candidate is root or lies below it. Both paths must
// already be resolved.
func Contains(root, candidate string) bool {
	relative, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		relative = strings.ToLower(relative)
	}
	return relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}
