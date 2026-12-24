package agentsession

import (
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/compiler"
)

func commandAnalysisRepo(t *testing.T) string {
	t.Helper()
	repo := setupStopBenchmarkRepo(t)
	writeFixtureFile(t, filepath.Join(repo, "policies", "rules.yml"), `rules:
  - id: deny-protected
    kind: deny_write
    paths: ['docs/spec.md', '**/*.lock']
    mode: block
    message: locked
  - id: forbid
    kind: forbid_command
    command_match: prefix
    commands: ['git push --force', 'npm publish', 'kubectl delete', 'rm -rf']
    mode: block
    message: forbidden
`)
	for _, path := range []string{"docs/spec.md", "docs/deep/a.md", "deep/x/y/z.lock", "free/a.md"} {
		writeFixtureFile(t, filepath.Join(repo, path), "x\n")
	}
	if _, err := compiler.CompileRepoPolicy(repo, "test"); err != nil {
		t.Fatal(err)
	}
	return repo
}

// Reconc itself recommends `reconc exec`, so no gate may lose sight of what it
// starts.
func TestPreToolUseJudgesEveryFormOfACommand(t *testing.T) {
	repo := commandAnalysisRepo(t)
	const git, operator, forbidden, protected = "git clean", "operator-only", "[forbid]", "[deny-protected]"
	for _, test := range []struct{ command, reason string }{
		{"reconc exec . -- git clean -fd", git},
		{"reconc exec . --staged --shell -- 'npm test && git clean -fd'", git},
		{"reconc exec . -- reconc hook pause .", operator},
		{"RECONC hook pause .", operator},
		{"reconc exec . -- npm publish", forbidden},
		{"reconc exec . -- rm docs/spec.md", protected},
		{"trap 'git clean -fd' EXIT", git},
		{"for c in status clean; do git $c -fd; done", git},
		{"kubectl -n prod delete pod x", forbidden},
		{"git push origin main --force", forbidden},
		{"npx npm publish", forbidden},
		{"echo x > docs/spec.md; cd docs", protected},
		{"cd docs\necho x > spec.md", protected},
		{"cd docs || exit 1; echo x > spec.md", protected},
		{"(cd docs; ls); echo x > docs/spec.md", protected},
		{"for f in docs/spec.md a.txt; do echo x > \"$f\"; done", protected},
		{"rm -r docs", protected},
		{"mv docs /tmp/docs", protected},
		{"mv deep/* free/", protected},
		{"git rm -r docs", protected},
		{"git -C docs rm spec.md", protected},
	} {
		result := RunPreToolUse(repo, preToolUsePayload(t, "Bash", map[string]interface{}{"command": test.command}))
		if result.ExitCode != 2 || !strings.Contains(result.Stderr, test.reason) {
			t.Errorf("%s: %+v, want a block for %q", test.command, result, test.reason)
		}
	}
	for _, command := range []string{
		`git -C "$DIR" status`,
		`git -C "$(git rev-parse --show-toplevel)" log -1`,
		`rm "$TMPDIR/x"`,
		`git reset --soft "$(git merge-base main HEAD)"`,
		"cd docs; echo x > notes.md",
		"cd /tmp; echo x > docs/spec.md",
		"rm -r free",
		"mv free other",
		"kubectl -n delete get pods",
		"reconc exec . --shell -- 'go test ./... && go vet ./...'",
		"for t in unit e2e; do ./scripts/$t.sh; done",
		`export GO=/usr/local/go/bin/go; $GO test ./...`,
		`find "$DIR" -type f -name '*.go'`,
		`git diff --name-only | xargs grep -n "$PATTERN"`,
		"nice -n10 npm test",
		"timeout -k5 60 npm test",
		"rm ~/a.lock",
	} {
		if result := RunPreToolUse(repo, preToolUsePayload(t, "Bash", map[string]interface{}{"command": command})); result.ExitCode != 0 {
			t.Errorf("%s: %+v, want it to pass", command, result)
		}
	}
}
