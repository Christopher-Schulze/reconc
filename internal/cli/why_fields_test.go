package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWhyShowsWhatNarrowsARule(t *testing.T) {
	repo := t.TempDir()
	policy := `rules:
  - id: generated
    kind: deny_write
    mode: block
    paths: ["gen/**"]
    exclude_paths: ["gen/manual/**"]
    message: Generated.
  - id: deploy
    kind: forbid_command
    mode: block
    commands: ["deploy"]
    command_match: prefix
    message: No.
`
	if err := os.WriteFile(filepath.Join(repo, ".reconc.yml"), []byte(policy), 0o644); err != nil {
		t.Fatal(err)
	}
	var output, errors bytes.Buffer
	if err := Run([]string{"refresh", repo}, "dev", &output, &errors); err != nil {
		t.Fatal(err, errors.String())
	}
	for rule, want := range map[string]string{"generated": "gen/manual/**", "deploy": "prefix"} {
		output.Reset()
		if err := Run([]string{"why", rule, repo}, "dev", &output, &errors); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(output.String(), want) {
			t.Errorf("why %s hides %q:\n%s", rule, want, output.String())
		}
	}
}
