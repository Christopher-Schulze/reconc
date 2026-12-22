package repositoryignore

import (
	"strings"
	"testing"
)

func TestBodyIgnoresBootstrapAndRemovalCandidates(t *testing.T) {
	for _, pattern := range []string{"*.reconc-candidate-*", "*.reconc-remove-candidate-*", "/tools/reconc/bin/hook-target"} {
		if !strings.Contains(Body(), pattern) {
			t.Fatalf("managed ignore body is missing %q", pattern)
		}
	}
}
