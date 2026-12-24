package hooks

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUserSettingsWithoutReconcEntriesAreNoInstallation(t *testing.T) {
	for kind, body := range map[string]string{
		KindClaudeCode: `{"permissions":{"allow":["Bash(ls:*)","Bash(reconc:*)"]}}`,
		KindCodex:      `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"say hi"}]}]}}`,
		KindCursor:     `{}`,
	} {
		t.Run(kind, func(t *testing.T) {
			repo := t.TempDir()
			definition, _ := lookupPlatformDefinition(kind)
			target := filepath.Join(repo, filepath.FromSlash(definition.TargetPath))
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			state := func() PlatformStatus {
				t.Helper()
				status, err := InspectPlatform(repo, kind)
				if err != nil {
					t.Fatal(err)
				}
				return status
			}
			if status := state(); status.State != StateAbsent || status.Installed {
				t.Fatalf("before the installation: %+v", status)
			}
			if _, err := Install(kind, repo, false); err != nil {
				t.Fatal(err)
			}
			if status := state(); status.State == StateAbsent || !status.Installed {
				t.Fatalf("installed: %+v", status)
			}
			if _, err := Uninstall(kind, repo); err != nil {
				t.Fatal(err)
			}
			if status := state(); status.State != StateAbsent {
				t.Fatalf("after the removal: %+v", status)
			}
		})
	}
}
