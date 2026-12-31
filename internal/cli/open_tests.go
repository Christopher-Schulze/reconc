package cli

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/runtime/agentsession"
	"reconc.dev/reconc/internal/testresult"
)

// openTestLines describes the failing tests that earlier work left here. They decide nothing.
// A test that the answer above already names as open is not repeated.
func openTestLines(root string, open ...string) []string {
	shown, gone, dropped, err := agentsession.OpenTests(root)
	if err != nil {
		return []string{"cannot be read: " + err.Error()}
	}
	var lines []string
	for _, note := range shown {
		if note.Test != "" && slices.ContainsFunc(open, func(point string) bool { return strings.Contains(point, testresult.Display(note.Test)+":") }) {
			continue
		}
		lines = append(lines, note.Text())
	}
	for _, note := range gone {
		lines = append(lines, note.Text()+"; no file names it any more, so the note ends")
	}
	if dropped > 0 && len(lines) > 0 {
		lines = append(lines, fmt.Sprintf("%d older notes were dropped", dropped))
	}
	return lines
}

func writeOpenTests(out io.Writer, lines []string) {
	for _, line := range lines {
		fmt.Fprintln(out, "noted:", line)
	}
}
