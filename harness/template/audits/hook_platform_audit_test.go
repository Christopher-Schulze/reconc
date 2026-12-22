package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

var generatedHookScaffoldFiles = []string{
	".codex/config.toml",
	".codex/hooks.json",
	".github/hooks/reconc.json",
	".cursor/hooks.json",
	".claude/settings.json",
	".devin/hooks.v1.json",
	".opencode/plugins/reconc.js",
	".agents/hooks.json",
	".kilo/plugin/reconc.js",
	".grok/hooks/reconc.json",
	".omp/extensions/reconc.ts",
	".pi/extensions/reconc.ts",
	".zcode/config.json",
}

func installGeneratedHookScaffold(t *testing.T, root string) {
	t.Helper()
	writeFile(t, root, stackConfigRel, `agent_hooks:
  require_codex_config: true
  require_codex_hook_file: true
  require_github_copilot_hooks: true
  require_cursor_hooks: true
  require_claude_settings: true
  require_opencode_plugin: true
  require_antigravity_hooks: true
  require_devin_hooks: true
  require_kilo_plugin: true
  require_grok_hooks: true
  require_omp_extension: true
  require_pi_extension: true
  require_zcode_hooks: true
`)
	wrapper, err := os.ReadFile(filepath.Join("..", "..", "..", "bin", "hook"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "tools/reconc/bin/hook", string(wrapper))
	if err := os.Chmod(filepath.Join(root, "tools", "reconc", "bin", "hook"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, relative := range generatedHookScaffoldFiles {
		data, err := os.ReadFile(filepath.Join("..", "repo-root-scaffold", filepath.FromSlash(relative)))
		if err != nil {
			t.Fatalf("read generated scaffold %s: %v", relative, err)
		}
		writeFile(t, root, relative, string(data))
	}
}

func TestMain(m *testing.M) {
	code := m.Run()
	if builtReconcDirectory != "" {
		_ = os.RemoveAll(builtReconcDirectory)
	}
	os.Exit(code)
}

var builtReconcDirectory string

// buildReconc builds the CLI of this checkout once. The audit asks it for the
// hook contract, so the tests run against the real answer.
var buildReconc = sync.OnceValues(func() (string, error) {
	directory, err := os.MkdirTemp("", "reconc-audit-cli-")
	if err != nil {
		return "", err
	}
	builtReconcDirectory = directory
	name := "reconc"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	command := exec.Command("go", "build", "-o", filepath.Join(directory, name), "./cmd/reconc")
	command.Dir = filepath.Join("..", "..", "..")
	if output, err := command.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build reconc: %w\n%s", err, output)
	}
	return directory, nil
})

func useBuiltReconc(t *testing.T) {
	t.Helper()
	directory, err := buildReconc()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RECONC_HOME", t.TempDir())
}

func TestAuditAgentHooksAcceptsAllGeneratedPlatforms(t *testing.T) {
	useBuiltReconc(t)
	root := t.TempDir()
	installGeneratedHookScaffold(t, root)

	if failures := auditAgentHooks(root); len(failures) > 0 {
		t.Fatalf("all generated hook platforms must pass:\n%s", strings.Join(failures, "\n"))
	}
}

func TestAuditAgentHooksRejectsContractDrift(t *testing.T) {
	useBuiltReconc(t)
	tests := []struct {
		name, relative, current, replacement string
	}{
		{"codex config", ".codex/config.toml", "hooks = true", "hooks = false"},
		{"codex route", ".codex/hooks.json", "codex-subagent-stop", "route-removed"},
		{"GitHub Copilot route", ".github/hooks/reconc.json", "copilot-subagent-stop", "route-removed"},
		{"cursor route", ".cursor/hooks.json", "cursor-session-end", "route-removed"},
		{"claude route", ".claude/settings.json", "claude-compaction-recovery", "route-removed"},
		{"devin route", ".devin/hooks.v1.json", "devin-user-prompt-submit", "route-removed"},
		{"opencode route", ".opencode/plugins/reconc.js", "opencode-pre-compaction", "route-removed"},
		{"antigravity route", ".agents/hooks.json", "antigravity-post-invocation", "route-removed"},
		{"kilo route", ".kilo/plugin/reconc.js", "kilo-user-prompt-submit", "route-removed"},
		{"grok route", ".grok/hooks/reconc.json", "grok-notification", "route-removed"},
		{"OMP route", ".omp/extensions/reconc.ts", "omp-post-compaction", "route-removed"},
		{"Pi route", ".pi/extensions/reconc.ts", "pi-continuation-", "route-removed-"},
		{"ZCode route", ".zcode/config.json", "zcode-permission-request", "route-removed"},
		{"devin guard timeout", ".devin/hooks.v1.json", `"timeout": 10`, `"timeout": 120`},
		{"antigravity guard timeout", ".agents/hooks.json", `"timeout": 10`, `"timeout": 120`},
		{"grok guard timeout", ".grok/hooks/reconc.json", `"timeout": 10`, `"timeout": 120`},
		{"grok observation timeout", ".grok/hooks/reconc.json", `"timeout": 5`, `"timeout": 120`},
		{"GitHub Copilot timeout", ".github/hooks/reconc.json", `"timeoutSec": 10`, `"timeoutSec": 120`},
		{"GitHub Copilot directory", ".github/hooks/reconc.json", `"cwd": "."`, `"cwd": ".."`},
		{"OMP Stop budget", ".omp/extensions/reconc.ts", `"omp-stop":{"timeoutMilliseconds":29000`, `"omp-stop":{"timeoutMilliseconds":120000`},
		{"Pi Stop budget", ".pi/extensions/reconc.ts", `"pi-stop":{"timeoutMilliseconds":30000`, `"pi-stop":{"timeoutMilliseconds":120000`},
		{"ZCode Stop budget", ".zcode/config.json", `"timeoutMs": 30000`, `"timeoutMs": 120000`},
		{"cursor login shell", ".cursor/hooks.json", "sh -c '", "sh -lc '"},
		{"antigravity login shell", ".agents/hooks.json", "sh -c '", "sh -lc '"},
		{"opencode project state", ".opencode/plugins/reconc.js", "\n", "\n// .reconc/runloop\n"},
		{"kilo pinned binary", ".kilo/plugin/reconc.js", "\n", "\n// reconc-0.6.0-darwin-arm64\n"},
	}
	root := t.TempDir()
	installGeneratedHookScaffold(t, root)
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(test.relative)))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), test.current) {
				t.Fatalf("fixture %s does not contain %q", test.relative, test.current)
			}
			writeFile(t, root, test.relative, strings.ReplaceAll(string(data), test.current, test.replacement))
			defer writeFile(t, root, test.relative, string(data))

			if failures := auditAgentHooks(root); len(failures) != 1 || !strings.Contains(failures[0], test.relative) {
				t.Fatalf("drift in %s must fail exactly once, got:\n%s", test.relative, strings.Join(failures, "\n"))
			}
		})
	}
}

func TestAuditAgentHooksRejectsMissingFilesAndBinary(t *testing.T) {
	useBuiltReconc(t)
	root := t.TempDir()
	installGeneratedHookScaffold(t, root)
	if err := os.Remove(filepath.Join(root, ".cursor", "hooks.json")); err != nil {
		t.Fatal(err)
	}
	if failures := auditAgentHooks(root); len(failures) != 1 || !strings.Contains(failures[0], "reconc hook install cursor") {
		t.Fatalf("missing Cursor hooks = %v", failures)
	}
	t.Setenv("PATH", t.TempDir())
	if failures := auditAgentHooks(root); len(failures) != 1 || !strings.Contains(failures[0], "no Reconc binary") {
		t.Fatalf("missing Reconc binary = %v", failures)
	}
}
