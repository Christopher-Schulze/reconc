package assurance

import (
	"strings"
	"testing"
)

// An apostrophe that starts no string must not hide the code below it.
func TestGuardSeesCodeBelowAnApostrophe(t *testing.T) {
	for _, test := range []struct {
		extension, source string
		visible           bool
	}{
		{".tsx", "return <p>Don't</p>\nCALL()", true},
		{".js", "const a = /'/\nCALL()", true},
		{".vue", "<p>It's \"so</p>\nCALL()", true},
		{".go", "// it's\nCALL()", true},
		{".go", "var a = `it's\nCALL()`", false},
		{".ts", "const a = `it's\nCALL()`", false},
		{".js", "const a = 'one \\\nCALL()'", false},
		{".py", "a = 'x'\nCALL()", true},
		{".py", "a = '''x\nCALL()'''", false},
		{".rs", "fn f<'a>(x: &'a str) { CALL() }", true},
		{".rs", "let c = '\"'; CALL()", true},
		{".rs", "let c = '\\''; CALL()", true},
		{".rs", "let s = \"one\nCALL()\"", false},
		{".rb", "a = 'one\nCALL()'", false},
		{".php", "$a = \"one\nCALL()\";", false},
		{".sh", "a='one\nCALL()'", false},
		{".ps1", "$a = \"one\nCALL()\"", false},
		{".cs", "var a = @\"one\nCALL()\";", false},
		{".cs", "var a = 'x';\nCALL();", true},
	} {
		lines := guardCodeLines(test.extension, strings.Split(test.source, "\n"))
		if visible := strings.Contains(strings.Join(lines, "\n"), "CALL("); visible != test.visible {
			t.Errorf("%s %q: visible %t, code %q", test.extension, test.source, visible, lines)
		}
	}
}
