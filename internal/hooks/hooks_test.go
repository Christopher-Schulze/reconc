package hooks

import (
	"encoding/json"
	stderrors "errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	rerrors "reconc.dev/reconc/internal/errors"
)

func TestGenerateGitPreCommitContainsReconcCI(t *testing.T) {
	a, err := Generate(KindGitPreCommit)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if a.Kind != KindGitPreCommit {
		t.Errorf("kind wrong: %s", a.Kind)
	}
	if !a.Executable {
		t.Error("git pre-commit should be marked executable")
	}
	if !strings.Contains(a.Content, "reconc ci") {
		t.Errorf("content should reference `reconc ci`, got: %s", a.Content)
	}
	for _, token := range []string{
		`stable_reconc="$reconc_dir/reconc-$reconc_os-$reconc_arch$reconc_ext"`,
		`"$reconc_dir"/reconc-*-"${reconc_os}-${reconc_arch}${reconc_ext}"`,
		`for reconc_dir in "$repo_root/tools/reconc/dist" "$repo_root/dist"`,
		`reconc binary resolution is ambiguous`,
		`"$repo_root/tools/reconc/.build/bin/reconc"`,
		`"$repo_root/.build/bin/reconc"`,
		`"$repo_root/reconc"`,
	} {
		if !strings.Contains(a.Content, token) {
			t.Errorf("pre-commit missing %q:\n%s", token, a.Content)
		}
	}
	if !strings.HasPrefix(a.Content, "#!/bin/sh") {
		t.Errorf("content should start with shebang, got: %s", a.Content[:50])
	}
}

func TestRepositoryHookWrapperMatchesGenerator(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	moduleRoot := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	data, err := os.ReadFile(filepath.Join(moduleRoot, "bin", "hook"))
	if err != nil {
		t.Fatal(err)
	}
	generated := GenerateWrapper()
	if string(data) != generated.Content {
		t.Fatal("bin/hook differs from the canonical version-independent wrapper generator")
	}
}

func TestHookWrapperResolvesStableAndUnambiguousArtifacts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX wrapper execution is covered on POSIX hosts")
	}
	repo := filepath.Join(t.TempDir(), "repo with spaces")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(repo, filepath.FromSlash(WrapperPath))
	if err := os.MkdirAll(filepath.Dir(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wrapper, []byte(GenerateWrapper().Content), 0o755); err != nil {
		t.Fatal(err)
	}
	platformOS := map[string]string{"darwin": "darwin", "linux": "linux"}[runtime.GOOS]
	if platformOS == "" {
		t.Skip("host OS is not supported by the wrapper")
	}
	platformArch := map[string]string{"arm64": "arm64", "amd64": "amd64"}[runtime.GOARCH]
	if platformArch == "" {
		t.Skip("host architecture is not supported by the wrapper")
	}
	dist := filepath.Join(repo, "tools", "reconc", "dist")
	if err := os.MkdirAll(dist, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFake := func(name, label string) string {
		path := filepath.Join(dist, name)
		content := "#!/bin/sh\nprintf '%s|%s\\n' '" + label + "' \"$*\"\n"
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	stableName := "reconc-" + platformOS + "-" + platformArch
	stable := writeFake(stableName, "stable")
	versionA := writeFake("reconc-0.5.0-"+platformOS+"-"+platformArch, "old")
	versionB := writeFake("reconc-0.6.0-"+platformOS+"-"+platformArch, "new")

	command := exec.Command("sh", wrapper, "codex-stop", repo)
	output, err := command.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "stable|hook runtime codex-stop") {
		t.Fatalf("stable artifact should win: err=%v output=%s", err, output)
	}
	if err := os.Remove(stable); err != nil {
		t.Fatal(err)
	}
	command = exec.Command("sh", wrapper, "codex-pre-tool-use", repo)
	output, err = command.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "ambiguous") {
		t.Fatalf("multiple versioned artifacts must fail closed: err=%v output=%s", err, output)
	}
	if err := os.Remove(versionA); err != nil {
		t.Fatal(err)
	}
	command = exec.Command("sh", wrapper, "codex-stop", repo)
	output, err = command.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "new|hook runtime codex-stop") {
		t.Fatalf("one versioned artifact should resolve: err=%v output=%s", err, output)
	}
	if _, err := os.Stat(versionB); err != nil {
		t.Fatal(err)
	}
}

func TestHookWrapperGrokPreToolFailsClosedWhenRuntimeIsUnavailable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX wrapper execution is covered on POSIX hosts")
	}
	repo := t.TempDir()
	wrapper := filepath.Join(repo, filepath.FromSlash(WrapperPath))
	if err := os.MkdirAll(filepath.Dir(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wrapper, []byte(GenerateWrapper().Content), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(wrapper, "grok-pre-tool-use", repo)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("Grok fail-closed wrapper returned an error: %v\n%s", err, output)
	}
	var decision map[string]string
	if err := json.Unmarshal(output, &decision); err != nil {
		t.Fatalf("Grok wrapper output is not decision JSON: %v\n%s", err, output)
	}
	if decision["decision"] != "deny" || decision["reason"] == "" {
		t.Fatalf("Grok wrapper did not deny: %#v", decision)
	}
}

func TestHookWrapperGrokPreToolFailsClosedOnMalformedRuntimeOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX wrapper execution is covered on POSIX hosts")
	}
	repo := t.TempDir()
	wrapper := filepath.Join(repo, filepath.FromSlash(WrapperPath))
	if err := os.MkdirAll(filepath.Dir(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wrapper, []byte(GenerateWrapper().Content), 0o755); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(repo, ".build", "bin", "reconc")
	if err := os.MkdirAll(filepath.Dir(binary), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf 'not-json\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command(wrapper, "grok-pre-tool-use", repo).CombinedOutput()
	if err != nil {
		t.Fatalf("Grok fail-closed wrapper returned an error: %v\n%s", err, output)
	}
	var decision map[string]string
	if err := json.Unmarshal(output, &decision); err != nil {
		t.Fatalf("Grok wrapper output is not decision JSON: %v\n%s", err, output)
	}
	if decision["decision"] != "deny" || decision["reason"] == "" {
		t.Fatalf("malformed runtime output did not fail closed: %#v", decision)
	}
}

func TestGenerateClaudeCodeIsValidJSON(t *testing.T) {
	a, err := Generate(KindClaudeCode)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	var payload map[string]interface{}
	if err := json.Unmarshal([]byte(a.Content), &payload); err != nil {
		t.Fatalf("content is not valid JSON: %v\n%s", err, a.Content)
	}
	if _, ok := payload["hooks"]; !ok {
		t.Errorf("expected 'hooks' key in Claude Code template")
	}
	if !strings.Contains(a.Content, "tools/reconc/bin/hook") ||
		!strings.Contains(a.Content, "claude-pre-tool-use") ||
		strings.Contains(a.Content, "reconc hook runtime") {
		t.Errorf("expected reconc routes in template")
	}
	if !strings.Contains(a.Content, "claude-user-prompt-submit") {
		t.Errorf("Claude Code template misses native user-prompt route")
	}
	if !strings.Contains(a.Content, "claude-permission-request") {
		t.Errorf("expected Claude Code permission-request route in template")
	}
	if !strings.Contains(a.Content, "tools/reconc/bin/hook") {
		t.Errorf("expected Claude Code hooks to prefer repo-local wrapper")
	}
	if !strings.Contains(a.Content, `"args": [`) ||
		!strings.Contains(a.Content, `"${CLAUDE_PROJECT_DIR}"`) {
		t.Errorf("expected Claude Code hooks to use exec-form args with CLAUDE_PROJECT_DIR")
	}
	if strings.Contains(a.Content, "sh -lc") ||
		strings.Contains(a.Content, `git -C \"$repo\" rev-parse --show-toplevel`) {
		t.Errorf("Claude Code hooks should use exec form without shell/git launcher")
	}
	if strings.Contains(a.Content, "tools/reconc/dist/reconc-0.6.0-darwin-arm64") {
		t.Errorf("Claude Code hooks should delegate binary fallback to the repo-local wrapper")
	}
	// PowerShell is Claude Code's shell tool on Windows without Git Bash.
	writeMatchers := "Edit|Write|MultiEdit|NotebookEdit|TabWrite|StrReplace|Delete|Bash|PowerShell"
	if !strings.Contains(a.Content, `"matcher": "`+writeMatchers+`"`) {
		t.Errorf("expected Claude Code PreToolUse/PermissionRequest to cover write/shell matchers")
	}
	// The MCP namespace is its own matcher group. Claude compares a matcher
	// built only from exact-match characters literally, so joining `mcp__.*`
	// into the alternation above would turn those exact names into an
	// unanchored regular expression.
	const mcpMatcher = "mcp__.*"
	if got := matchersForEvent(t, a.Content, "hooks", "PreToolUse"); strings.Join(got, " ") != writeMatchers+" "+mcpMatcher {
		t.Errorf("Claude PreToolUse matcher = %v", got)
	}
	if got := matchersForEvent(t, a.Content, "hooks", "PermissionRequest"); strings.Join(got, "|") != writeMatchers {
		t.Errorf("Claude PermissionRequest matcher = %v", got)
	}
	if got := matchersForEvent(t, a.Content, "hooks", "PostToolUse"); strings.Join(got, " ") != "Read|"+writeMatchers+" "+mcpMatcher {
		t.Errorf("Claude PostToolUse matcher = %v", got)
	}
	if got := matchersForEvent(t, a.Content, "hooks", "PostToolUseFailure"); strings.Join(got, " ") != "Read|"+writeMatchers+" "+mcpMatcher {
		t.Errorf("Claude PostToolUseFailure matcher = %v", got)
	}
	if !strings.Contains(a.Content, "claude-mcp-before") || !strings.Contains(a.Content, "claude-mcp-after") {
		t.Errorf("Claude template misses the MCP namespace routes")
	}
	if got := matchersForEvent(t, a.Content, "hooks", "SessionStart"); strings.Join(got, " ") != "startup|resume|clear|fork compact" {
		t.Errorf("Claude SessionStart matcher = %v; forked sessions need the start route", got)
	}
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command   string   `json:"command"`
				Args      []string `json:"args"`
				OnFailure string   `json:"onFailure"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(a.Content), &settings); err != nil {
		t.Fatal(err)
	}
	blocking := map[string]bool{"claude-pre-tool-use": true, "claude-pre-skill-shell-command": true, "claude-mcp-before": true, "claude-permission-request": true, "claude-config-change": true}
	for event, groups := range settings.Hooks {
		for _, group := range groups {
			for _, hook := range group.Hooks {
				// Exec form needs a real executable on Windows; sh runs the
				// wrapper script with the same process cost on POSIX.
				// The end of a turn also carries the seconds that the host waits.
				words := 3
				if len(hook.Args) > 1 && (hook.Args[1] == "claude-stop" || hook.Args[1] == "claude-subagent-stop") {
					words = 4
				}
				if hook.Command != "sh" || len(hook.Args) != words || words == 4 && hook.Args[3] != "600" || hook.Args[0] != "${CLAUDE_PROJECT_DIR}/tools/reconc/bin/hook" {
					t.Errorf("%s hook is not the sh exec form: %+v", event, hook)
				}
				if want := blocking[hook.Args[1]]; (hook.OnFailure == "block") != want {
					t.Errorf("%s route %s onFailure=%q, want block=%v", event, hook.Args[1], hook.OnFailure, want)
				}
			}
		}
	}
}

func TestGenerateCodexIsValidJSON(t *testing.T) {
	a, err := Generate(KindCodex)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	var payload map[string]interface{}
	if err := json.Unmarshal([]byte(a.Content), &payload); err != nil {
		t.Fatalf("content is not valid JSON: %v\n%s", err, a.Content)
	}
	if !strings.Contains(a.Content, "codex-pre-tool-use") {
		t.Errorf("expected codex routes in template")
	}
	if got := matchersForEvent(t, a.Content, "hooks", "SessionStart"); strings.Join(got, " ") != "startup|resume|clear|fork compact" {
		t.Errorf("Codex SessionStart matcher = %v; forked threads need the start route", got)
	}
	// SessionEnd remains native in the pinned Codex contract.
	if !strings.Contains(a.Content, "codex-session-end") || !strings.Contains(a.Content, `"SessionEnd"`) {
		t.Errorf("Codex template misses the native SessionEnd route")
	}
	if strings.Contains(a.Content, "codex-post-tool-use-failure") || strings.Contains(a.Content, `"PostToolUseFailure"`) {
		t.Errorf("Codex template retained unsupported PostToolUseFailure routing")
	}
	if !strings.Contains(a.Content, "codex-user-prompt-submit") {
		t.Errorf("Codex template misses native user-prompt route")
	}
	if !strings.Contains(a.Content, "codex-permission-request") {
		t.Errorf("expected codex permission-request route in template")
	}
	if got := matchersForEvent(t, a.Content, "hooks", "PreToolUse"); strings.Join(got, " ") != codexLocalToolMatcher+" ^mcp__" {
		t.Errorf("Codex PreToolUse matcher = %v", got)
	}
	if got := matchersForEvent(t, a.Content, "hooks", "PermissionRequest"); strings.Join(got, "|") != "*" {
		t.Errorf("Codex PermissionRequest matcher = %v", got)
	}
	if got := matchersForEvent(t, a.Content, "hooks", "PostToolUse"); strings.Join(got, " ") != codexLocalToolMatcher+" ^mcp__" {
		t.Errorf("Codex PostToolUse matcher = %v", got)
	}
	if !strings.Contains(a.Content, "codex-mcp-before") || !strings.Contains(a.Content, "codex-mcp-after") {
		t.Errorf("Codex template misses the MCP namespace routes")
	}
	// codex-rs/hooks/src/engine/discovery.rs clamps SessionEnd to three seconds
	// and warns above it; a larger declared timeout would be dead configuration.
	if timeout := codexHookTimeout(t, payload, "SessionEnd"); timeout != 3 {
		t.Errorf("Codex SessionEnd timeout = %v, want the host-accepted 3", timeout)
	}
	if strings.Contains(a.Content, "sh -lc") {
		t.Errorf("Codex hooks should rely on the host shell instead of spawning a nested shell")
	}
}

// codexHookTimeout returns the declared timeout of the first hook entry for an
// event, so a host-imposed bound can be asserted on the parsed document instead
// of on a substring that a command line could satisfy by accident.
func codexHookTimeout(t *testing.T, payload map[string]interface{}, event string) float64 {
	t.Helper()
	hooks, ok := payload["hooks"].(map[string]interface{})
	if !ok {
		t.Fatalf("generated Codex hooks have no hooks object")
	}
	groups, ok := hooks[event].([]interface{})
	if !ok || len(groups) == 0 {
		t.Fatalf("generated Codex hooks have no %s group", event)
	}
	group, ok := groups[0].(map[string]interface{})
	if !ok {
		t.Fatalf("generated Codex %s group is not an object", event)
	}
	entries, ok := group["hooks"].([]interface{})
	if !ok || len(entries) == 0 {
		t.Fatalf("generated Codex %s group has no hook entries", event)
	}
	entry, ok := entries[0].(map[string]interface{})
	if !ok {
		t.Fatalf("generated Codex %s hook entry is not an object", event)
	}
	timeout, ok := entry["timeout"].(float64)
	if !ok {
		t.Fatalf("generated Codex %s hook entry has no numeric timeout", event)
	}
	return timeout
}

func TestGenerateCursorIsValidJSON(t *testing.T) {
	a, err := Generate(KindCursor)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	var payload map[string]interface{}
	if err := json.Unmarshal([]byte(a.Content), &payload); err != nil {
		t.Fatalf("content is not valid JSON: %v\n%s", err, a.Content)
	}
	if a.TargetPath != CursorHooksPath {
		t.Fatalf("target path = %s", a.TargetPath)
	}
	for _, token := range []string{
		`"version": 1`,
		`"beforeSubmitPrompt"`,
		`"preToolUse"`,
		`"beforeShellExecution"`,
		`"afterShellExecution"`,
		`"postToolUseFailure"`,
		`"afterFileEdit"`,
		`"afterTabFileEdit"`,
		`"stop"`,
		`"failClosed": true`,
		`"loop_limit": 10`,
		`"matcher": "Read|Write|Edit|MultiEdit|StrReplace|Delete|FileEdit|TabRead|TabWrite|Shell"`,
		`"matcher": "Write|Edit|MultiEdit|StrReplace|Delete|FileEdit|TabWrite"`,
		"cursor-pre-tool-use",
		"cursor-user-prompt-submit",
		"cursor-post-tool-use-failure",
		"cursor-after-file-edit",
		"cursor-stop",
		"tools/reconc/bin/hook",
	} {
		if !strings.Contains(a.Content, token) {
			t.Fatalf("Cursor hook template missing %q:\n%s", token, a.Content)
		}
	}
	for _, forbidden := range []string{"beforeReadFile", "beforeTabFileRead", "cursor-before-read-file", "cursor-before-tab-file-read"} {
		if strings.Contains(a.Content, forbidden) {
			t.Fatalf("Cursor hook template should not spawn pre-execution hooks for read-only events %q:\n%s", forbidden, a.Content)
		}
	}
	if got := matchersForEvent(t, a.Content, "hooks", "preToolUse"); strings.Join(got, "|") != "Write|Edit|MultiEdit|StrReplace|Delete|FileEdit|TabWrite" {
		t.Errorf("Cursor preToolUse matcher = %v", got)
	}
	if got := matchersForEvent(t, a.Content, "hooks", "postToolUse"); strings.Join(got, "|") != "Read|Write|Edit|MultiEdit|StrReplace|Delete|FileEdit|TabRead|TabWrite|Shell" {
		t.Errorf("Cursor postToolUse matcher = %v", got)
	}
}

func TestRuntimeCommandPrefersRepoLocalHookWrapper(t *testing.T) {
	cmd := runtimeCommand("/repo", "cursor-post-tool-use")
	for _, token := range []string{
		`repo="/repo"`,
		`hook="$repo/tools/reconc/bin/hook"`,
		`if [ -x "$hook" ]; then exec "$hook" cursor-post-tool-use "$repo"; fi`,
		`git -C "$repo" rev-parse --show-toplevel`,
		`RECONC_HOOK_REPO_RESOLVED=1 exec "$repo/tools/reconc/bin/hook" cursor-post-tool-use "$repo"`,
	} {
		if !strings.Contains(cmd, token) {
			t.Fatalf("runtime command missing %q:\n%s", token, cmd)
		}
	}
	for _, forbidden := range []string{
		`tools/reconc/dist/reconc-0.6.0-darwin-arm64`,
		`exec reconc hook runtime cursor-post-tool-use "$repo"`,
		`for bin in`,
	} {
		if strings.Contains(cmd, forbidden) {
			t.Fatalf("runtime command should delegate %q to wrapper:\n%s", forbidden, cmd)
		}
	}
}

func TestShellRuntimeCommandAvoidsNestedShell(t *testing.T) {
	cmd := shellRuntimeCommand(".", "codex-post-tool-use")
	for _, token := range []string{
		`repo="."`,
		`hook="$repo/tools/reconc/bin/hook"`,
		`if [ -x "$hook" ]; then exec "$hook" codex-post-tool-use "$repo"; fi`,
		`git -C "$repo" rev-parse --show-toplevel`,
		`RECONC_HOOK_REPO_RESOLVED=1 exec "$repo/tools/reconc/bin/hook" codex-post-tool-use "$repo"`,
	} {
		if !strings.Contains(cmd, token) {
			t.Fatalf("shell runtime command missing %q:\n%s", token, cmd)
		}
	}
	if strings.Contains(cmd, "sh -lc") {
		t.Fatalf("shell runtime command must not spawn a nested shell:\n%s", cmd)
	}
}

func TestGenerateAntigravityIsValidJSON(t *testing.T) {
	a, err := Generate(KindAntigravity)
	if err != nil {
		t.Fatalf("generate antigravity: %v", err)
	}
	if a.TargetPath != AntigravityHooksPath {
		t.Fatalf("target path = %s", a.TargetPath)
	}
	var payload map[string]interface{}
	if err := json.Unmarshal([]byte(a.Content), &payload); err != nil {
		t.Fatalf("content is not valid JSON: %v\n%s", err, a.Content)
	}
	if _, ok := payload["reconc"].(map[string]interface{}); !ok {
		t.Fatalf("expected top-level reconc hook definition, got:\n%s", a.Content)
	}
	for _, token := range []string{
		`"PreInvocation"`,
		`"PreToolUse"`,
		`"PostToolUse"`,
		`"PostInvocation"`,
		`"Stop"`,
		`"matcher": "read_file|write_file|edit_file|view_file|write_to_file|replace_file_content|multi_replace_file_content|list_dir|find_by_name|grep_search|run_command"`,
		`"matcher": "write_file|edit_file|write_to_file|replace_file_content|multi_replace_file_content|run_command|manage_task"`,
		"antigravity-pre-invocation",
		"antigravity-pre-tool-use",
		"antigravity-post-tool-use",
		"antigravity-post-invocation",
		"antigravity-stop",
		"tools/reconc/bin/hook",
	} {
		if !strings.Contains(a.Content, token) {
			t.Fatalf("Antigravity hook template missing %q:\n%s", token, a.Content)
		}
	}
	if got := matchersForEvent(t, a.Content, "reconc", "PreToolUse"); strings.Join(got, "|") != "write_file|edit_file|write_to_file|replace_file_content|multi_replace_file_content|run_command|manage_task" {
		t.Errorf("Antigravity PreToolUse matcher = %v", got)
	}
	if got := matchersForEvent(t, a.Content, "reconc", "PostToolUse"); strings.Join(got, "|") != "read_file|write_file|edit_file|view_file|write_to_file|replace_file_content|multi_replace_file_content|list_dir|find_by_name|grep_search|run_command" {
		t.Errorf("Antigravity PostToolUse matcher = %v", got)
	}
}

func TestGenerateUnknownKind(t *testing.T) {
	_, err := Generate("not-a-kind")
	if err == nil {
		t.Fatal("expected error for unknown kind")
	}
}

func matchersForEvent(t *testing.T, content string, rootKey string, event string) []string {
	t.Helper()
	var payload map[string]interface{}
	if err := json.Unmarshal([]byte(content), &payload); err != nil {
		t.Fatalf("content is not valid JSON: %v", err)
	}
	root, ok := payload[rootKey].(map[string]interface{})
	if !ok {
		t.Fatalf("missing %s map", rootKey)
	}
	rawEntries, ok := root[event].([]interface{})
	if !ok {
		t.Fatalf("missing %s.%s entries", rootKey, event)
	}
	var matchers []string
	for _, raw := range rawEntries {
		entry, ok := raw.(map[string]interface{})
		if !ok {
			t.Fatalf("%s.%s entry is not an object", rootKey, event)
		}
		if matcher, ok := entry["matcher"].(string); ok {
			matchers = append(matchers, matcher)
		}
	}
	return matchers
}

func TestInstallGitPreCommit(t *testing.T) {
	repo := t.TempDir()
	c := exec.Command("git", "init", "--quiet")
	c.Dir = repo
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}

	report, err := Install(KindGitPreCommit, repo, false)
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if report.Action != "created" {
		t.Errorf("expected 'created', got %s", report.Action)
	}
	if report.TargetPath != GitPreCommitPath {
		t.Errorf("target path wrong: %s", report.TargetPath)
	}
	target := filepath.Join(repo, ".git", "hooks", "pre-commit")
	_, err = os.Stat(target)
	if err != nil {
		t.Fatalf("hook missing: %v", err)
	}
	if !executableFile(target) {
		t.Error("hook should be executable")
	}
}

// gitInitRepo is a small helper that runs `git init` in the given dir
// (and only in that dir, not the test process cwd).
func gitInitRepo(t *testing.T, dir string) {
	t.Helper()
	c := exec.Command("git", "init", "--quiet")
	c.Dir = dir
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git init in %s: %v\n%s", dir, err, out)
	}
}

func statusByKind(t *testing.T, repo, kind string) PlatformStatus {
	t.Helper()
	reports, err := InspectPlatforms(repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, report := range reports {
		if report.Kind == kind {
			return report
		}
	}
	t.Fatalf("status for %s not found", kind)
	return PlatformStatus{}
}

func TestInstallGitPreCommitIsIdempotentWithoutForce(t *testing.T) {
	repo := t.TempDir()
	gitInitRepo(t, repo)

	if _, err := Install(KindGitPreCommit, repo, false); err != nil {
		t.Fatalf("first install: %v", err)
	}
	report, err := Install(KindGitPreCommit, repo, false)
	if err != nil {
		t.Fatalf("second install: %v", err)
	}
	if report.Action != "unchanged" {
		t.Fatalf("second install action = %s, want unchanged", report.Action)
	}
}

func TestInstallGitPreCommitRefusesDifferentHookWithoutForce(t *testing.T) {
	repo := t.TempDir()
	gitInitRepo(t, repo)
	target := filepath.Join(repo, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(target, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := Install(KindGitPreCommit, repo, false)
	if err == nil || !strings.Contains(err.Error(), "foreign hook") {
		t.Fatalf("expected existing-hook refusal, got %v", err)
	}
}

func TestInstallGitPreCommitUsesActiveCoreHooksPath(t *testing.T) {
	repo := t.TempDir()
	gitInitRepo(t, repo)
	command := exec.Command("git", "-C", repo, "config", "core.hooksPath", ".githooks")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git config: %v: %s", err, output)
	}
	legacy := filepath.Join(repo, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(legacy, []byte("foreign legacy hook\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	report, err := Install(KindGitPreCommit, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if report.TargetPath != ".githooks/pre-commit" {
		t.Fatalf("target = %q, want .githooks/pre-commit", report.TargetPath)
	}
	if data, err := os.ReadFile(legacy); err != nil || string(data) != "foreign legacy hook\n" {
		t.Fatalf("inactive legacy hook changed: data=%q err=%v", data, err)
	}
	if status := statusByKind(t, repo, KindGitPreCommit); status.State != StateConfigured {
		t.Fatalf("installed active hook status = %+v", status)
	}
}

func TestInstallGitPreCommitRefusesSharedExternalHooksPath(t *testing.T) {
	repo := t.TempDir()
	gitInitRepo(t, repo)
	external := t.TempDir()
	command := exec.Command("git", "-C", repo, "config", "core.hooksPath", external)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git config: %v: %s", err, output)
	}
	if _, err := Install(KindGitPreCommit, repo, false); err == nil || !strings.Contains(err.Error(), "shared hooks directory") {
		t.Fatalf("external hooks path error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(external, "pre-commit")); !os.IsNotExist(err) {
		t.Fatalf("external hooks directory was modified: %v", err)
	}
}

func TestInstallGitPreCommitRefusesRepositorySymlinkToExternalHooksPath(t *testing.T) {
	repo := t.TempDir()
	gitInitRepo(t, repo)
	external := t.TempDir()
	createDirectoryLinkForTest(t, external, filepath.Join(repo, ".githooks"))
	command := exec.Command("git", "-C", repo, "config", "core.hooksPath", ".githooks")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git config: %v: %s", err, output)
	}
	if _, err := Install(KindGitPreCommit, repo, false); err == nil || !strings.Contains(err.Error(), "shared hooks directory") {
		t.Fatalf("symlinked hooks path error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(external, "pre-commit")); !os.IsNotExist(err) {
		t.Fatalf("external hooks directory was modified through symlink: %v", err)
	}
}

func TestInstallGitPreCommitSupportsLinkedWorktreeCommonHooks(t *testing.T) {
	mainRepo := t.TempDir()
	gitInitRepo(t, mainRepo)
	commit := exec.Command("git", "-C", mainRepo, "-c", "user.name=reconc-test", "-c", "user.email=reconc-test@example.com", "commit", "--quiet", "--allow-empty", "-m", "initial")
	if output, err := commit.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, output)
	}
	worktree := filepath.Join(t.TempDir(), "linked")
	add := exec.Command("git", "-C", mainRepo, "worktree", "add", "--quiet", "--detach", worktree)
	if output, err := add.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v: %s", err, output)
	}
	if _, err := Install(KindGitPreCommit, worktree, false); err != nil {
		t.Fatalf("install in linked worktree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mainRepo, ".git", "hooks", "pre-commit")); err != nil {
		t.Fatalf("common hook missing: %v", err)
	}
	if status := statusByKind(t, worktree, KindGitPreCommit); status.State != StateConfigured {
		t.Fatalf("linked-worktree status = %+v", status)
	}
}

func TestInstallGitPreCommitForceOverwrites(t *testing.T) {
	repo := t.TempDir()
	gitInitRepo(t, repo)

	if _, err := Install(KindGitPreCommit, repo, false); err != nil {
		t.Fatalf("first install: %v", err)
	}
	target := filepath.Join(repo, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(target, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	report, err := Install(KindGitPreCommit, repo, true)
	if err != nil {
		t.Fatalf("force install: %v", err)
	}
	if report.Action != "updated" {
		t.Errorf("expected 'updated', got %s", report.Action)
	}
}

func TestInstallGitPreCommitNonGitDirReturnsError(t *testing.T) {
	repo := t.TempDir()
	_, err := Install(KindGitPreCommit, repo, false)
	if err == nil {
		t.Fatal("expected error for non-git dir")
	}
	if !strings.Contains(err.Error(), "active Git hooks path") {
		t.Errorf("expected active Git hooks path error, got: %v", err)
	}
}

func TestInstallClaudeCodeCreatesFreshFile(t *testing.T) {
	repo := t.TempDir()
	report, err := Install(KindClaudeCode, repo, false)
	if err != nil {
		t.Fatalf("install claude-code: %v", err)
	}
	if report.Action != "created" {
		t.Errorf("expected action=created, got %s", report.Action)
	}
	data, err := os.ReadFile(filepath.Join(repo, ClaudeCodeSettingsPath))
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	if !strings.Contains(string(data), `tools/reconc/bin/hook`) ||
		!strings.Contains(string(data), `claude-session-start`) ||
		strings.Contains(string(data), `reconc hook runtime`) {
		t.Errorf("expected reconc session-start entry in settings.json, got:\n%s", string(data))
	}
}

func TestInstallClaudeCodeMergesExistingConfig(t *testing.T) {
	repo := t.TempDir()
	// Pre-existing settings.json with a user setting + a hand-written
	// non-reconc hook entry that reconc must NOT remove.
	pre := `{
  "editor": "vscode",
  "hooks": {
    "SessionStart": [
      { "hooks": [ { "type": "command", "command": "echo user-custom" } ] }
    ]
  }
}`
	if err := os.MkdirAll(filepath.Join(repo, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ClaudeCodeSettingsPath), []byte(pre), 0o644); err != nil {
		t.Fatal(err)
	}

	report, err := Install(KindClaudeCode, repo, false)
	if err != nil {
		t.Fatalf("install claude-code: %v", err)
	}
	if report.Action != "updated" {
		t.Errorf("expected action=updated, got %s", report.Action)
	}
	data, _ := os.ReadFile(filepath.Join(repo, ClaudeCodeSettingsPath))
	got := string(data)
	// User's non-reconc settings preserved.
	if !strings.Contains(got, `"editor": "vscode"`) {
		t.Errorf("user's editor setting lost:\n%s", got)
	}
	if !strings.Contains(got, `"echo user-custom"`) {
		t.Errorf("user's hand-written hook lost:\n%s", got)
	}
	// reconc's hooks present.
	if !strings.Contains(got, "tools/reconc/bin/hook") ||
		!strings.Contains(got, "claude-session-start") ||
		strings.Contains(got, "reconc hook runtime") {
		t.Errorf("reconc hook not merged in:\n%s", got)
	}
}

func TestInstallClaudeCodeIsIdempotent(t *testing.T) {
	repo := t.TempDir()
	if _, err := Install(KindClaudeCode, repo, false); err != nil {
		t.Fatalf("first install: %v", err)
	}
	if _, err := Install(KindClaudeCode, repo, false); err != nil {
		t.Fatalf("second install: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(repo, ClaudeCodeSettingsPath))
	// Count how many SessionStart hook entries are reconc-owned.
	// Should be exactly one even after running install twice.
	count := strings.Count(string(data), "claude-session-start")
	if count != 1 {
		t.Errorf("expected exactly 1 reconc session-start entry after double install, got %d\nfile:\n%s",
			count, string(data))
	}
}

func TestInstallCodexCreatesFreshFile(t *testing.T) {
	repo := t.TempDir()
	report, err := Install(KindCodex, repo, false)
	if err != nil {
		t.Fatalf("install codex: %v", err)
	}
	if report.Action != "created" {
		t.Errorf("expected action=created, got %s", report.Action)
	}
	if !strings.Contains(report.NextAction, "/hooks") {
		t.Errorf("a changed Codex hook file must point at the /hooks trust review: %q", report.NextAction)
	}
	again, err := Install(KindCodex, repo, false)
	if err != nil {
		t.Fatalf("reinstall codex: %v", err)
	}
	if again.Action != "unchanged" || strings.Contains(again.NextAction, "/hooks") {
		t.Errorf("an unchanged Codex hook file needs no new trust review: %+v", again)
	}
	data, _ := os.ReadFile(filepath.Join(repo, CodexHooksPath))
	if !strings.Contains(string(data), "tools/reconc/bin/hook") ||
		!strings.Contains(string(data), "codex-pre-tool-use") ||
		strings.Contains(string(data), "reconc hook runtime") {
		t.Errorf("expected reconc command in codex hooks.json, got:\n%s", string(data))
	}
}

func TestInstallCursorCreatesFreshFile(t *testing.T) {
	repo := t.TempDir()
	report, err := Install(KindCursor, repo, false)
	if err != nil {
		t.Fatalf("install cursor: %v", err)
	}
	if report.Action != "created" {
		t.Errorf("expected action=created, got %s", report.Action)
	}
	data, err := os.ReadFile(filepath.Join(repo, CursorHooksPath))
	if err != nil {
		t.Fatalf("read cursor hooks: %v", err)
	}
	content := string(data)
	if !strings.Contains(content, "tools/reconc/bin/hook") ||
		!strings.Contains(content, "cursor-pre-tool-use") ||
		!strings.Contains(content, `"failClosed": true`) ||
		strings.Contains(content, "reconc hook runtime") {
		t.Fatalf("expected Cursor reconc command and failClosed hooks, got:\n%s", content)
	}
}

func TestInstallCursorRemovesStaleReconcReadHooks(t *testing.T) {
	repo := t.TempDir()
	target := filepath.Join(repo, CursorHooksPath)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	pre := `{
  "version": 1,
  "hooks": {
    "beforeReadFile": [
      {
        "command": "sh -lc 'repo=\".\"; hook=\"$repo/tools/reconc/bin/hook\"; if [ -x \"$hook\" ]; then exec \"$hook\" cursor-before-read-file \"$repo\"; fi; repo=\"$(git -C \"$repo\" rev-parse --show-toplevel 2>/dev/null || printf \"%s\" \"$repo\")\"; RECONC_HOOK_REPO_RESOLVED=1 exec \"$repo/tools/reconc/bin/hook\" cursor-before-read-file \"$repo\"'",
        "failClosed": true
      }
    ],
    "beforeTabFileRead": [
      {
        "command": "sh -lc 'repo=\".\"; hook=\"$repo/tools/reconc/bin/hook\"; if [ -x \"$hook\" ]; then exec \"$hook\" cursor-before-tab-file-read \"$repo\"; fi; repo=\"$(git -C \"$repo\" rev-parse --show-toplevel 2>/dev/null || printf \"%s\" \"$repo\")\"; RECONC_HOOK_REPO_RESOLVED=1 exec \"$repo/tools/reconc/bin/hook\" cursor-before-tab-file-read \"$repo\"'",
        "failClosed": true
      }
    ]
  }
}`
	if err := os.WriteFile(target, []byte(pre), 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := Install(KindCursor, repo, false)
	if err != nil {
		t.Fatalf("install cursor: %v", err)
	}
	if len(report.DroppedUserEdits) != 2 {
		t.Fatalf("expected two stale reconc read hooks to be reported as removed, got %v", report.DroppedUserEdits)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	for _, forbidden := range []string{"beforeReadFile", "beforeTabFileRead", "cursor-before-read-file", "cursor-before-tab-file-read"} {
		if strings.Contains(content, forbidden) {
			t.Fatalf("stale reconc read hook %q should be removed:\n%s", forbidden, content)
		}
	}
}

func TestInstallCursorPreservesUserOwnedStaleEventEntries(t *testing.T) {
	repo := t.TempDir()
	target := filepath.Join(repo, CursorHooksPath)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	pre := `{
  "version": 1,
  "hooks": {
    "beforeReadFile": [
      {
        "command": "echo user-read-hook",
        "failClosed": false
      },
      {
        "command": "sh -lc 'repo=\".\"; hook=\"$repo/tools/reconc/bin/hook\"; if [ -x \"$hook\" ]; then exec \"$hook\" cursor-before-read-file \"$repo\"; fi; repo=\"$(git -C \"$repo\" rev-parse --show-toplevel 2>/dev/null || printf \"%s\" \"$repo\")\"; RECONC_HOOK_REPO_RESOLVED=1 exec \"$repo/tools/reconc/bin/hook\" cursor-before-read-file \"$repo\"'",
        "failClosed": true
      }
    ]
  }
}`
	if err := os.WriteFile(target, []byte(pre), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(KindCursor, repo, false); err != nil {
		t.Fatalf("install cursor: %v", err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.Contains(content, "echo user-read-hook") {
		t.Fatalf("user-owned stale event entry must be preserved:\n%s", content)
	}
	if strings.Contains(content, "cursor-before-read-file") {
		t.Fatalf("reconc-owned stale read entry must be removed while preserving user entry:\n%s", content)
	}
}

func TestInstallCursorPreservesUserHooksAcrossRepeatedInstall(t *testing.T) {
	repo := t.TempDir()
	target := filepath.Join(repo, CursorHooksPath)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"version":1,"user_setting":{"enabled":true},"hooks":{"preToolUse":[{"command":"echo user-pre"}],"beforeReadFile":[{"command":"echo user-read"}]}}`)
	if err := os.WriteFile(target, original, 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := Install(KindCursor, repo, false); err != nil {
			t.Fatalf("install %d: %v", i+1, err)
		}
	}
	installed, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		UserSetting map[string]bool `json:"user_setting"`
		Hooks       map[string][]struct {
			Command string `json:"command"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(installed, &document); err != nil {
		t.Fatal(err)
	}
	if !document.UserSetting["enabled"] || len(document.Hooks["beforeReadFile"]) != 1 || document.Hooks["beforeReadFile"][0].Command != "echo user-read" {
		t.Fatalf("unrelated Cursor configuration was changed: %s", installed)
	}
	pre := document.Hooks["preToolUse"]
	if len(pre) != 2 || pre[0].Command != "echo user-pre" || !strings.Contains(pre[1].Command, "cursor-pre-tool-use") {
		t.Fatalf("repeated install duplicated or replaced pre-tool hooks: %s", installed)
	}
}

func TestInstallAntigravityCreatesFreshFile(t *testing.T) {
	repo := t.TempDir()
	report, err := Install(KindAntigravity, repo, false)
	if err != nil {
		t.Fatalf("install antigravity: %v", err)
	}
	if report.Action != "created" {
		t.Errorf("expected action=created, got %s", report.Action)
	}
	data, err := os.ReadFile(filepath.Join(repo, AntigravityHooksPath))
	if err != nil {
		t.Fatalf("read antigravity hooks: %v", err)
	}
	content := string(data)
	if !strings.Contains(content, "tools/reconc/bin/hook") ||
		!strings.Contains(content, "antigravity-pre-tool-use") ||
		!strings.Contains(content, `"reconc"`) ||
		strings.Contains(content, "reconc hook runtime") {
		t.Fatalf("expected Antigravity reconc command, got:\n%s", content)
	}
}

func TestInstallAntigravityMergesExistingHooks(t *testing.T) {
	repo := t.TempDir()
	target := filepath.Join(repo, AntigravityHooksPath)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	pre := `{"user-hook":{"Stop":[{"type":"command","command":"./scripts/user.sh"}]}}`
	if err := os.WriteFile(target, []byte(pre), 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := Install(KindAntigravity, repo, false)
	if err != nil {
		t.Fatalf("install antigravity: %v", err)
	}
	if report.Action != "updated" {
		t.Errorf("expected updated, got %s", report.Action)
	}
	data, _ := os.ReadFile(target)
	got := string(data)
	if !strings.Contains(got, `"user-hook"`) || !strings.Contains(got, `./scripts/user.sh`) {
		t.Fatalf("user Antigravity hook lost:\n%s", got)
	}
	if !strings.Contains(got, "antigravity-stop") {
		t.Fatalf("reconc Antigravity hook missing:\n%s", got)
	}
}

func TestInstallClaudeCodeMalformedJSONRejected(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ClaudeCodeSettingsPath), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Install(KindClaudeCode, repo, false)
	if err == nil {
		t.Fatal("expected error on malformed JSON without --force")
	}
	// With --force it should overwrite, preserving the original bytes
	// in a hash-addressed backup instead of discarding them.
	report, err := Install(KindClaudeCode, repo, true)
	if err != nil {
		t.Errorf("--force should overwrite malformed JSON; got: %v", err)
	}
	if report.BackupPath == "" {
		t.Fatal("expected BackupPath for forced overwrite of malformed JSON")
	}
	backup, err := os.ReadFile(report.BackupPath)
	if err != nil {
		t.Fatalf("backup file should exist: %v", err)
	}
	if string(backup) != "{not json" {
		t.Errorf("backup must hold the original bytes, got %q", string(backup))
	}
	// A second forced install over the same malformed content must not
	// fail on the already-existing backup.
	if err := os.WriteFile(filepath.Join(repo, ClaudeCodeSettingsPath), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(KindClaudeCode, repo, true); err != nil {
		t.Errorf("repeated forced install must reuse the backup: %v", err)
	}
}

func TestInstallUnknownKind(t *testing.T) {
	_, err := Install("not-a-kind", t.TempDir(), false)
	if err == nil {
		t.Fatal("expected error for unknown kind")
	}
}

func TestPolicySourceErrorTypeUsed(t *testing.T) {
	_, err := Generate("not-a-kind")
	var pse *rerrors.PolicySourceError
	if !stderrors.As(err, &pse) {
		t.Errorf("expected *PolicySourceError, got %T", err)
	}
}

// --- classifier + user-edit surfacing -------------------------------

func TestClassifyHookEntryCanonicalVsModified(t *testing.T) {
	canonical := `reconc hook runtime claude-session-start "$CLAUDE_PROJECT_DIR"`
	canonicalSignatures := map[string]struct{}{commandSignature(canonical, nil): {}}
	mkEntry := func(cmd string) map[string]interface{} {
		return map[string]interface{}{
			"hooks": []interface{}{
				map[string]interface{}{"type": "command", "command": cmd},
			},
		}
	}
	cases := []struct {
		name string
		cmd  string
		want HookEntryClass
	}{
		{"canonical", canonical, CanonicalReconc},
		{"user modified with --debug", canonical + " --debug", ModifiedReconc},
		{"user wrapped in sh -c", `sh -c 'reconc hook runtime claude-session-start .'`, ModifiedReconc},
		{"user custom echo", `echo user-custom`, NonReconc},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := classifyHookEntry(mkEntry(c.cmd), canonicalSignatures)
			if got != c.want {
				t.Errorf("classifyHookEntry(%q) = %d, want %d", c.cmd, got, c.want)
			}
		})
	}
}

func TestClassifyCursorDirectCommandEntry(t *testing.T) {
	canonical := `sh -lc 'reconc hook runtime cursor-pre-tool-use .'`
	canonicalSignatures := map[string]struct{}{commandSignature(canonical, nil): {}}
	entry := map[string]interface{}{
		"command":    canonical,
		"failClosed": true,
	}
	if firstHookCommand([]interface{}{entry}) != canonical {
		t.Fatalf("direct Cursor command was not discovered")
	}
	if got := classifyHookEntry(entry, canonicalSignatures); got != CanonicalReconc {
		t.Fatalf("direct Cursor command classified as %d", got)
	}
	modified := map[string]interface{}{"command": canonical + " --debug"}
	if got := classifyHookEntry(modified, canonicalSignatures); got != ModifiedReconc {
		t.Fatalf("modified direct Cursor command classified as %d", got)
	}
}

func TestClassifyClaudeExecArgsByFullArgv(t *testing.T) {
	canonical := map[string]interface{}{
		"hooks": []interface{}{
			map[string]interface{}{
				"type":    "command",
				"command": "${CLAUDE_PROJECT_DIR}/tools/reconc/bin/hook",
				"args":    []interface{}{"claude-session-start", "${CLAUDE_PROJECT_DIR}"},
			},
		},
	}
	canonicalSignatures := hookSignatureSet([]interface{}{canonical})
	if got := classifyHookEntry(canonical, canonicalSignatures); got != CanonicalReconc {
		t.Fatalf("canonical exec-form hook classified as %d", got)
	}
	wrongArgs := map[string]interface{}{
		"hooks": []interface{}{
			map[string]interface{}{
				"type":    "command",
				"command": "${CLAUDE_PROJECT_DIR}/tools/reconc/bin/hook",
				"args":    []interface{}{"claude-stop", "${CLAUDE_PROJECT_DIR}"},
			},
		},
	}
	if got := classifyHookEntry(wrongArgs, canonicalSignatures); got != ModifiedReconc {
		t.Fatalf("same command with wrong args must be modified, got %d", got)
	}
}

func TestAntigravityManagedDetectionAcceptsWrapper(t *testing.T) {
	managed := map[string]interface{}{
		"PreInvocation": []interface{}{
			map[string]interface{}{
				"type":    "command",
				"command": `sh -lc 'repo="."; exec "$repo/tools/reconc/bin/hook" antigravity-pre-invocation "$repo"'`,
			},
		},
	}
	if !antigravityHookObjectIsReconcManaged(managed) {
		t.Fatal("expected repo-local wrapper Antigravity hook to be reconc-managed")
	}
	unrelated := map[string]interface{}{
		"PreInvocation": []interface{}{
			map[string]interface{}{
				"type":    "command",
				"command": `./scripts/custom-hook.sh`,
			},
		},
	}
	if antigravityHookObjectIsReconcManaged(unrelated) {
		t.Fatal("custom Antigravity hook must not be treated as reconc-managed")
	}
}

func TestInstallReportsDroppedUserEdits(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Pre-existing settings with a user-modified reconc entry (adds
	// --debug to the canonical command).
	preExisting := `{
  "hooks": {
    "SessionStart": [
      { "hooks": [ { "type": "command", "command": "reconc hook runtime claude-session-start --debug \"$CLAUDE_PROJECT_DIR\"" } ] }
    ]
  }
}`
	if err := os.WriteFile(filepath.Join(repo, ClaudeCodeSettingsPath), []byte(preExisting), 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := Install(KindClaudeCode, repo, false)
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if len(report.DroppedUserEdits) == 0 {
		t.Fatal("expected DroppedUserEdits to report the --debug entry")
	}
	found := false
	for _, e := range report.DroppedUserEdits {
		if strings.Contains(e, "--debug") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected --debug entry in DroppedUserEdits, got %v", report.DroppedUserEdits)
	}
}

func TestGenerateOpenCodePlugin(t *testing.T) {
	a, err := Generate(KindOpenCode)
	if err != nil {
		t.Fatalf("generate opencode: %v", err)
	}
	if a.TargetPath != OpenCodePluginPath {
		t.Fatalf("target path wrong: %s", a.TargetPath)
	}
	for _, token := range []string{
		"tool.execute.before",
		"tool.execute.after",
		"permission.ask",
		"experimental.session.compacting",
		"session.idle",
		"session.deleted",
		"opencode-pre-tool-use",
		"opencode-post-tool-use",
		"opencode-stop",
		`const wrapper = repo + "/tools/reconc/bin/hook"`,
		`return [wrapper, event, repo]`,
		`return [binary, "hook", "runtime", event, repo]`,
		`result.invalidUTF8 || result.truncated`,
		"Policy, session state, and continuation decisions stay in the Go runtime",
	} {
		if !strings.Contains(a.Content, token) {
			t.Fatalf("OpenCode plugin missing %q:\n%s", token, a.Content)
		}
	}
	if !strings.Contains(a.Content, "chat.message") || !strings.Contains(a.Content, "opencode-user-prompt-submit") {
		t.Fatalf("OpenCode plugin misses native user-prompt route:\n%s", a.Content)
	}
}

func TestGenerateOpenCodePluginLeanContinuationPrompt(t *testing.T) {
	a, err := Generate(KindOpenCode)
	if err != nil {
		t.Fatalf("generate opencode: %v", err)
	}
	// The plugin forwards the bounded Go response. It must not embed a second
	// project workflow, task parser, or prompt policy.
	for _, want := range []string{
		`const continuation = continuationFrom(result, budget.maxOutputBytes)`,
		`client.session.promptAsync({`,
		`messageID,`,
		`parts: [{ type: "text", text: continuation.reason }]`,
		`const stopEvent = "opencode-stop"`,
		`const result = await run(stopEvent`,
	} {
		if !strings.Contains(a.Content, want) {
			t.Fatalf("OpenCode continuation prompt missing %q:\n%s", want, a.Content)
		}
	}
	for _, banned := range []string{
		"legacyRunLoopPrompt",
		"STFU & LET ME COOK",
		"docs/task-loop-workflow.md",
		"no_progress_guard",
		"Bun.write",
		`Bun.spawn(["git"`,
		`client.session.prompt({`,
		`reconc-0.6.0-`,
		`tools/reconc/dist`,
	} {
		if strings.Contains(a.Content, banned) {
			t.Fatalf("OpenCode continuation prompt must not re-inject entry ceremony %q:\n%s", banned, a.Content)
		}
	}
}

func TestGenerateOpenCodePluginDelegatesStateToGoRuntime(t *testing.T) {
	a, err := Generate(KindOpenCode)
	if err != nil {
		t.Fatalf("generate opencode: %v", err)
	}
	content := a.Content

	for _, forbidden := range []string{"readState", "writeState", "stopMarker", "currentTask", "currentHead", "currentDirtyState", "runLoopPrompt"} {
		if strings.Contains(content, forbidden) {
			t.Fatalf("OpenCode adapter must not own %q; the Go runtime owns policy and state", forbidden)
		}
	}
	// The budget covers the shared 1.x adapter plus the OpenCode 2.x setup()
	// that maps 2.x domain hooks onto it; neither owns policy or state.
	if len(content) > 44*1024 {
		t.Fatalf("OpenCode adapter is not thin: %d bytes", len(content))
	}
	for _, forbidden := range []string{"new Response(proc.stdout).text()", "new Response(proc.stderr).text()"} {
		if strings.Contains(content, forbidden) {
			t.Fatalf("OpenCode adapter retained unbounded subprocess read %q", forbidden)
		}
	}
}

func TestGeneratedBunPluginsExposeOnlyClassifiedDirectHooks(t *testing.T) {
	disposition := map[string]bool{
		"chat.message":                         true,
		"permission.ask":                       true,
		"tool.execute.before":                  true,
		"tool.execute.after":                   true,
		"experimental.session.compacting":      true,
		"command.execute.before":               false,
		"shell.env":                            false,
		"experimental.compaction.autocontinue": false,
		"experimental.text.complete":           false,
		"tool.definition":                      false,
	}
	for _, kind := range []string{KindOpenCode, KindKilo} {
		artifact, err := Generate(kind)
		if err != nil {
			t.Fatal(err)
		}
		for hook, used := range disposition {
			present := strings.Contains(artifact.Content, `"`+hook+`": async`)
			if present != used {
				t.Fatalf("%s direct hook %s present=%v, want %v", kind, hook, present, used)
			}
		}
		for _, event := range []string{"session.created", "session.compacted", "session.deleted", "session.idle", "message.part.updated"} {
			if !strings.Contains(artifact.Content, `event?.type === "`+event+`"`) {
				t.Fatalf("%s event subscriber misses %s", kind, event)
			}
		}
	}
}

func TestInstallOpenCodeCreatesPlugin(t *testing.T) {
	repo := t.TempDir()
	report, err := Install(KindOpenCode, repo, false)
	if err != nil {
		t.Fatalf("install opencode: %v", err)
	}
	if report.Action != "created" {
		t.Fatalf("expected created, got %s", report.Action)
	}
	data, err := os.ReadFile(filepath.Join(repo, OpenCodePluginPath))
	if err != nil {
		t.Fatalf("read opencode plugin: %v", err)
	}
	if !strings.Contains(string(data), "Managed by reconc") || !strings.Contains(string(data), "opencode-session-start") {
		t.Fatalf("unexpected opencode plugin:\n%s", string(data))
	}
}

func TestInstallOpenCodeRefusesNonReconcExistingWithoutForce(t *testing.T) {
	repo := t.TempDir()
	target := filepath.Join(repo, OpenCodePluginPath)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("export const UserPlugin = async () => ({})\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(KindOpenCode, repo, false); err == nil {
		t.Fatal("expected non-reconc plugin overwrite refusal")
	}
	if _, err := Install(KindOpenCode, repo, true); err != nil {
		t.Fatalf("force install should overwrite: %v", err)
	}
}

func TestGenerateScaffoldArtifactMapsGitHookToSourceControlledPath(t *testing.T) {
	artifact, err := GenerateScaffoldArtifact(KindGitPreCommit)
	if err != nil {
		t.Fatalf("generate scaffold git hook: %v", err)
	}
	if artifact.TargetPath != GitPreCommitScaffoldPath {
		t.Fatalf("scaffold git target = %s, want %s", artifact.TargetPath, GitPreCommitScaffoldPath)
	}
	if !artifact.Executable {
		t.Fatal("scaffold git hook must remain executable")
	}
	if !strings.Contains(artifact.Content, "reconc ci") {
		t.Fatalf("scaffold git hook lost reconc ci content:\n%s", artifact.Content)
	}
}

func TestSyncRepoRootScaffoldWritesGeneratorArtifacts(t *testing.T) {
	scaffoldRoot := t.TempDir()
	report, err := SyncRepoRootScaffold(scaffoldRoot)
	if err != nil {
		t.Fatalf("sync scaffold: %v", err)
	}
	if len(report.Artifacts) != len(ScaffoldKinds())+1 {
		t.Fatalf("synced %d artifacts, want %d: %+v", len(report.Artifacts), len(ScaffoldKinds())+1, report.Artifacts)
	}
	for _, kind := range ScaffoldKinds() {
		artifact, err := GenerateScaffoldArtifact(kind)
		if err != nil {
			t.Fatalf("generate scaffold artifact %s: %v", kind, err)
		}
		target := filepath.Join(scaffoldRoot, filepath.FromSlash(artifact.TargetPath))
		data, err := os.ReadFile(target)
		if err != nil {
			t.Fatalf("read synced %s at %s: %v", kind, artifact.TargetPath, err)
		}
		if string(data) != artifact.Content {
			t.Fatalf("synced %s differs from generator", kind)
		}
		info, err := os.Stat(target)
		if err != nil {
			t.Fatalf("stat synced %s: %v", kind, err)
		}
		if artifact.Executable && !executableFile(target) {
			t.Fatalf("synced %s must be executable", kind)
		}
		if runtime.GOOS != "windows" && !artifact.Executable && info.Mode()&0o111 != 0 {
			t.Fatalf("synced %s must not be executable, mode=%v", kind, info.Mode())
		}
	}
	patch, err := os.ReadFile(filepath.Join(scaffoldRoot, filepath.FromSlash(DSHPatchPath)))
	if err != nil || string(patch) != GenerateDSHPatch().Content {
		t.Fatalf("synced DSH activation patch differs from generator: %v", err)
	}

	second, err := SyncRepoRootScaffold(scaffoldRoot)
	if err != nil {
		t.Fatalf("second sync scaffold: %v", err)
	}
	for _, artifact := range second.Artifacts {
		if artifact.Action != "unchanged" {
			t.Fatalf("second sync should be idempotent, got %+v", second.Artifacts)
		}
	}
}

func TestSyncRepoRootScaffoldRejectsMissingPath(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "repo-root-scaffold")
	_, err := SyncRepoRootScaffold(missing)
	if err == nil || !strings.Contains(err.Error(), "scaffold path does not exist") {
		t.Fatalf("expected missing scaffold error, got %v", err)
	}
}

func TestTemplateRepoRootScaffoldHooksMatchGenerator(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	moduleRoot := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	scaffoldRoot := filepath.Join(moduleRoot, "harness", "template", "repo-root-scaffold")
	if info, err := os.Stat(scaffoldRoot); err != nil || !info.IsDir() {
		t.Fatalf("template repo-root-scaffold missing at %s: %v", scaffoldRoot, err)
	}
	for _, kind := range ScaffoldKinds() {
		artifact, err := GenerateScaffoldArtifact(kind)
		if err != nil {
			t.Fatalf("generate scaffold artifact %s: %v", kind, err)
		}
		target := filepath.Join(scaffoldRoot, filepath.FromSlash(artifact.TargetPath))
		data, err := os.ReadFile(target)
		if err != nil {
			t.Fatalf("template scaffold missing %s at %s: %v", kind, artifact.TargetPath, err)
		}
		if string(data) != artifact.Content {
			t.Fatalf("template scaffold %s at %s differs from generator; run `reconc hook sync-scaffold tools/reconc/harness/template/repo-root-scaffold`", kind, artifact.TargetPath)
		}
		info, err := os.Stat(target)
		if err != nil {
			t.Fatalf("stat template scaffold %s: %v", kind, err)
		}
		if artifact.Executable && !executableFile(target) {
			t.Fatalf("template scaffold %s must be executable", kind)
		}
		if runtime.GOOS != "windows" && !artifact.Executable && info.Mode()&0o111 != 0 {
			t.Fatalf("template scaffold %s must not be executable, mode=%v", kind, info.Mode())
		}
	}
	patch, err := os.ReadFile(filepath.Join(scaffoldRoot, filepath.FromSlash(DSHPatchPath)))
	if err != nil || string(patch) != GenerateDSHPatch().Content {
		t.Fatalf("template DSH activation patch differs from generator: %v", err)
	}
}

// --- merge validates array type -------------------------------------

func TestInstallSurfacesNonArrayHooksEvent(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	// User accidentally made hooks.SessionStart an OBJECT not an array.
	pre := `{
  "hooks": {
    "SessionStart": { "note": "I did this wrong" }
  }
}`
	if err := os.WriteFile(filepath.Join(repo, ClaudeCodeSettingsPath), []byte(pre), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(KindClaudeCode, repo, false); err == nil || !strings.Contains(err.Error(), "pass --force") {
		t.Fatalf("unforced install error = %v", err)
	}
	report, err := Install(KindClaudeCode, repo, true)
	if err != nil {
		t.Fatalf("forced install: %v", err)
	}
	// Explicit force replaces the malformed shape and reports it through
	// DroppedUserEdits so the CLI can warn.
	found := false
	for _, e := range report.DroppedUserEdits {
		if strings.Contains(e, "SessionStart") && strings.Contains(e, "object") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected non-array SessionStart to be reported, got: %v", report.DroppedUserEdits)
	}
}

// TestMergeReconcHooksAcceptsEveryCanonicalEntry proves a multi-entry event
// (SessionStart carries session-start plus compaction-recovery) reinstalls
// without falsely reporting its second canonical entry as a replaced user
// edit.
func TestMergeReconcHooksAcceptsEveryCanonicalEntry(t *testing.T) {
	entry := func(route string) interface{} {
		return map[string]interface{}{
			"hooks": []interface{}{
				map[string]interface{}{
					"type":    "command",
					"command": "${CLAUDE_PROJECT_DIR}/tools/reconc/bin/hook",
					"args":    []interface{}{route, "${CLAUDE_PROJECT_DIR}"},
				},
			},
		}
	}
	generated := map[string]interface{}{
		"hooks": map[string]interface{}{
			"SessionStart": []interface{}{entry("claude-session-start"), entry("claude-compaction-recovery")},
		},
	}
	existing := map[string]interface{}{
		"hooks": map[string]interface{}{
			"SessionStart": []interface{}{entry("claude-session-start"), entry("claude-compaction-recovery")},
		},
	}
	diff := mergeReconcHooks(existing, generated, MergeOptions{KeepUserEdits: false})
	if len(diff.Removed) != 0 {
		t.Fatalf("identical canonical entries must never be reported as replaced user edits: %v", diff.Removed)
	}
	modified := map[string]interface{}{
		"hooks": map[string]interface{}{
			"SessionStart": []interface{}{entry("claude-session-start"), entry("claude-tampered-route")},
		},
	}
	diff = mergeReconcHooks(modified, generated, MergeOptions{KeepUserEdits: false})
	if len(diff.Removed) != 1 {
		t.Fatalf("a genuinely modified reconc entry must still be reported: %v", diff.Removed)
	}
}

func antigravityHookObjectIsReconcManaged(value interface{}) bool {
	events, ok := value.(map[string]interface{})
	if !ok {
		return false
	}
	for _, rawEntries := range events {
		entries, ok := rawEntries.([]interface{})
		if !ok {
			continue
		}
		for _, rawEntry := range entries {
			entry, ok := rawEntry.(map[string]interface{})
			if ok && hookEntryContainsReconcInvocation(entry) {
				return true
			}
		}
	}
	return false
}
