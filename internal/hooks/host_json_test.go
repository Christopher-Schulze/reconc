package hooks

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostJSONKeepsShellOperatorsReadableAndAcceptsLegacyEscapes(t *testing.T) {
	repo := t.TempDir()
	if _, err := Install(KindGitHubCopilot, repo, false); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(repo, filepath.FromSlash(GitHubCopilotHooksPath))
	current, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(current), `"& sh `) || strings.Contains(string(current), `\u0026`) {
		t.Fatalf("installed host JSON must keep shell operators unescaped:\n%s", current)
	}
	fresh, err := InspectPlatform(repo, KindGitHubCopilot)
	if err != nil {
		t.Fatal(err)
	}
	var legacy bytes.Buffer
	json.HTMLEscape(&legacy, current)
	if !strings.Contains(legacy.String(), `\u0026`) {
		t.Fatal("fixture must contain an escaped operator")
	}
	if err := os.WriteFile(target, legacy.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	upgraded, err := InspectPlatform(repo, KindGitHubCopilot)
	if err != nil {
		t.Fatal(err)
	}
	if upgraded.State != fresh.State || upgraded.Detail != fresh.Detail {
		t.Fatalf("a legacy-escaped install must keep its status: fresh=%s/%q legacy=%s/%q", fresh.State, fresh.Detail, upgraded.State, upgraded.Detail)
	}
	if err := os.WriteFile(target, bytes.Replace(legacy.Bytes(), []byte("copilot-stop"), []byte("copilot-stopp"), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	drifted, err := InspectPlatform(repo, KindGitHubCopilot)
	if err != nil {
		t.Fatal(err)
	}
	if drifted.State != StateDegraded {
		t.Fatalf("a changed command must still be drift: %s/%q", drifted.State, drifted.Detail)
	}
}

// The user owns everything in a settings file that Reconc did not write.
func TestInstallAndUninstallKeepForeignBytes(t *testing.T) {
	const settings = `{
    "zeta": 9007199254740993,
    "model": "opus",
    "ratio": 1.0,
    "list": [1, 2,
       3],
    "text": "a \u003c b \\ \" c",
    "hooks": {
        "Stop": [
            {"hooks": [{"type": "command", "command": "say done", "timeout": 5.50}]}
        ]
    },
    "alpha": {"b": 1, "a": 12345678901234567890}
}`
	for name, before := range map[string]string{
		"spaces": settings + "\n", "no final newline": settings, "tabs": strings.ReplaceAll(settings, "    ", "\t") + "\n",
		"windows lines": strings.ReplaceAll(settings, "\n", "\r\n") + "\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			repo := t.TempDir()
			target := filepath.Join(repo, ".claude", "settings.json")
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte(before), 0o600); err != nil {
				t.Fatal(err)
			}
			read := func() string {
				body, err := os.ReadFile(target)
				if err != nil {
					t.Fatal(err)
				}
				return string(body)
			}
			if _, err := Install(KindClaudeCode, repo, false); err != nil {
				t.Fatal(err)
			}
			installed := read()
			if !json.Valid([]byte(installed)) || !strings.Contains(installed, "PreToolUse") {
				t.Fatalf("installed:\n%s", installed)
			}
			for line := range strings.Lines(strings.TrimRight(before, "}\r\n")) {
				if text := strings.TrimRight(line, "\r\n,"); strings.Count(installed, text) == 0 {
					t.Errorf("install changed %q in\n%s", text, installed)
				}
			}
			if strings.Contains(before, "\r\n") && strings.Count(installed, "\n") != strings.Count(installed, "\r\n") {
				t.Error("install mixed the line ends")
			}
			if again, err := Install(KindClaudeCode, repo, false); err != nil || again.Action != "unchanged" || read() != installed {
				t.Fatalf("a second install changed the file: %+v %v", again, err)
			}
			if _, err := Uninstall(KindClaudeCode, repo); err != nil {
				t.Fatal(err)
			}
			want := before
			if !strings.HasSuffix(want, "\n") {
				want += "\n"
			}
			if got := read(); got != want {
				t.Fatalf("after install and uninstall:\n%s\nwant\n%s", got, want)
			}
		})
	}
}
