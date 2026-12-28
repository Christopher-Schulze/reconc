package hooks

import "testing"

func TestInlineCodexHooksAreAccepted(t *testing.T) {
	inline := "[[hooks.Stop]]\n[[hooks.Stop.hooks]]\ntype = \"command\"\ncommand = \"true\"\n"
	if _, err := decodeTOMLSectionBoolean([]byte(inline), "features", "hooks"); err != nil {
		t.Error(err)
	}
	if _, err := decodeTOMLSectionBoolean([]byte("hooks = true\n"), "features", "hooks"); err == nil {
		t.Error("a misplaced switch is accepted")
	}
}
