package ingest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Rules that somebody wrote and nobody reads must not go unnoticed.
func TestUnreadPolicyIsNamed(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		"AGENTS.md":              "# A\n\n```reconc\nrules: []\n```\n\n```yaml reconc\nrules: []\n```\n\n- item\n  ```reconc\n  rules: []\n  ```\n\ntext about ```reconc here\n\n~~~Reconc\n~~~\n\n```reconcile\n```\n\n```reconc\nrules: []\n",
		".reconc.yml":            "include: [\"policies/more/*.yml\"]\nrules: []\n",
		"policies/ok.yml":        "rules: []\n",
		"policies/more/also.yml": "rules: []\n",
		"policies/team/x.yml":    "rules: []\n",
		"policies/u.YML":         "rules: []\n",
		"policies/readme.md":     "# P\n",
	} {
		name = filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bundle, err := LoadPolicySources(root)
	if err != nil {
		t.Fatal(err)
	}
	var places []string
	for _, warning := range bundle.UnreadPolicy() {
		place, _, _ := strings.Cut(warning, " ")
		places = append(places, place)
	}
	if want := []string{"AGENTS.md:7", "AGENTS.md:12", "AGENTS.md:18", "AGENTS.md:24", "policies/team/x.yml", "policies/u.YML"}; !slices.Equal(places, want) {
		t.Errorf("not read: %q\nwant: %q", places, want)
	}
}
