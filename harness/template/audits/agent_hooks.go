package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"reconc-harness/template/audits/lib/reconcbinary"
)

const codexConfigRel = ".codex/config.toml"

type hookStatus struct {
	Kind       string `json:"kind"`
	TargetPath string `json:"target_path"`
	State      string `json:"state"`
	Detail     string `json:"detail"`
}

// auditAgentHooks requires the hook files the stack config names to be the ones
// Reconc generates. `reconc hook status` compares them, so this audit repeats
// neither routes nor timeouts. State that only exists on one machine, such as a
// host that has hooks disabled, never fails the repository.
func auditAgentHooks(root string) []string {
	cfg, cfgFailures := loadStackConfig(root)
	if len(cfgFailures) > 0 {
		return cfgFailures
	}
	var failures []string
	if cfg.AgentHooks.RequireCodexConfig {
		content, err := readAuditFile(filepath.Join(root, filepath.FromSlash(codexConfigRel)))
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s missing or unreadable: %v", codexConfigRel, err))
		} else if !strings.Contains(string(content), "hooks = true") {
			failures = append(failures, fmt.Sprintf("%s does not enable hooks; set `hooks = true`", codexConfigRel))
		}
	}
	required := requiredHookKinds(cfg.AgentHooks)
	if len(required) == 0 {
		return failures
	}
	statuses, err := readHookStatus(root)
	if err != nil {
		return append(failures, fmt.Sprintf("read agent hook status: %v", err))
	}
	for _, kind := range required {
		status, known := statuses[kind]
		if !known {
			failures = append(failures, fmt.Sprintf("the Reconc binary does not support the required hook %q; update Reconc", kind))
			continue
		}
		switch status.State {
		case "absent", "degraded", "shadowed":
			failures = append(failures, fmt.Sprintf("%s: %s; run `reconc hook install %s .`", status.TargetPath, status.Detail, kind))
		}
	}
	return failures
}

func requiredHookKinds(cfg agentHooksConfig) []string {
	var kinds []string
	for _, hook := range []struct {
		required bool
		kind     string
	}{
		{cfg.RequireCodexHookFile, "codex"},
		{cfg.RequireGitHubCopilot, "github-copilot"},
		{cfg.RequireCursorHooks, "cursor"},
		{cfg.RequireClaudeSettings, "claude-code"},
		{cfg.RequireOpenCodePlugin, "opencode"},
		{cfg.RequireDevinHooks, "devin-cli"},
		{cfg.RequireAntigravityHooks, "antigravity"},
		{cfg.RequireKiloPlugin, "kilo"},
		{cfg.RequireGrokHooks, "grok"},
		{cfg.RequireOMPExtension, "omp"},
		{cfg.RequireDSHExtension, "dsh"},
		{cfg.RequirePiExtension, "pi"},
		{cfg.RequireZCodeHooks, "zcode"},
	} {
		if hook.required {
			kinds = append(kinds, hook.kind)
		}
	}
	return kinds
}

func readHookStatus(root string) (map[string]hookStatus, error) {
	binary, err := findReconc(root)
	if err != nil {
		return nil, err
	}
	command, cancel := commandWithTimeout(shortAuditCommandTimeout, binary, "hook", "status", root, "--json")
	defer cancel()
	output, err := runPreparedAuditCommand(command, false)
	if err != nil {
		return nil, fmt.Errorf("%s hook status: %w", binary, err)
	}
	var entries []hookStatus
	if err := json.Unmarshal(output, &entries); err != nil {
		return nil, fmt.Errorf("%s hook status returned invalid JSON: %w", binary, err)
	}
	statuses := make(map[string]hookStatus, len(entries))
	for _, entry := range entries {
		statuses[entry.Kind] = entry
	}
	return statuses, nil
}

// findReconc prefers the binary of this repository over the one on PATH.
func findReconc(root string) (string, error) {
	for _, relative := range []string{reconcbinary.RelativePath(), ".build/bin/reconc", "reconc"} {
		path := filepath.Join(root, filepath.FromSlash(relative))
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return path, nil
		}
	}
	path, err := exec.LookPath("reconc")
	if err != nil {
		return "", fmt.Errorf("no Reconc binary in the repository or on PATH: %w", err)
	}
	return path, nil
}
