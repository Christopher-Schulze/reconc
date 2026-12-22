package runtime

import (
	"math/rand/v2"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/shellcommand"
)

// TestShellWhitespaceFastPathMatchesTheScan compares the shortcut with the
// complete scan over generated commands of every quoting and spacing.
func TestShellWhitespaceFastPathMatchesTheScan(t *testing.T) {
	pieces := []string{"go", "test", " ", "  ", "\t", "\n", "\r\n", "\\", "\\\n", "\\\r\n", "'", `"`, "`", ";", "&&", "|", "a b", "-run=X"}
	random := rand.New(rand.NewPCG(1, 2))
	shortcuts := 0
	for range 50_000 {
		var command strings.Builder
		for range random.IntN(8) {
			command.WriteString(pieces[random.IntN(len(pieces))])
		}
		text := command.String()
		stripped := shellcommand.StripLineContinuations(text)
		if hasOnlySingleInnerSpaces(stripped) {
			shortcuts++
		}
		if got, want := normalizeShellWhitespace(text), collapseShellWhitespace(stripped); got != want {
			t.Fatalf("normalizeShellWhitespace(%q) = %q, scan gives %q", text, got, want)
		}
	}
	if shortcuts == 0 {
		t.Fatal("no generated command took the shortcut")
	}
}
