package main

import (
	"reflect"
	"testing"
)

func TestRequiredHookKindsBySwitch(t *testing.T) {
	hosts := map[string]string{
		"require_codex_config":         "", // Checked separately from the hook file.
		"require_codex_hook_file":      "codex",
		"require_github_copilot_hooks": "github-copilot",
		"require_cursor_hooks":         "cursor",
		"require_claude_settings":      "claude-code",
		"require_opencode_plugin":      "opencode",
		"require_devin_hooks":          "devin-cli",
		"require_antigravity_hooks":    "antigravity",
		"require_kilo_plugin":          "kilo",
		"require_grok_hooks":           "grok",
		"require_omp_extension":        "omp",
		"require_dsh_extension":        "dsh",
		"require_pi_extension":         "pi",
		"require_zcode_hooks":          "zcode",
	}
	config := reflect.TypeFor[agentHooksConfig]()
	for i := range config.NumField() {
		key := config.Field(i).Tag.Get("yaml")
		t.Run(key, func(t *testing.T) {
			want, known := hosts[key]
			if !known {
				t.Fatalf("no expected host for %q", key)
			}
			var settings agentHooksConfig
			reflect.ValueOf(&settings).Elem().Field(i).SetBool(true)
			got := requiredHookKinds(settings)
			if want == "" && len(got) == 0 {
				return
			}
			if len(got) != 1 || got[0] != want {
				t.Fatalf("only %s enabled: got %q, want %q", key, got, want)
			}
		})
		delete(hosts, key)
	}
	if len(hosts) > 0 {
		t.Errorf("missing switches: %v", hosts)
	}
}
