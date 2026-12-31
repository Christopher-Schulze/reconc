package hooks

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestReconcCommandOwnedRequiresAnExecutablePosition proves ownership is
// decided on what an entry runs, not on the wrapper path appearing anywhere in
// its text. A user hook that only mentions the path would otherwise be
// classified as Reconc-owned and dropped on the next install.
func TestReconcCommandOwnedRequiresAnExecutablePosition(t *testing.T) {
	cases := []struct {
		name      string
		signature string
		owned     bool
	}{
		{
			name:      "claude exec form",
			signature: commandSignature("${CLAUDE_PROJECT_DIR}/tools/reconc/bin/hook", []interface{}{"claude-stop", "${CLAUDE_PROJECT_DIR}"}),
			owned:     true,
		},
		{
			name:      "zcode interpreter exec form",
			signature: commandSignature("sh", []interface{}{WrapperPath, "zcode-pre-tool-use", "."}),
			owned:     true,
		},
		{
			name:      "plain shell form",
			signature: commandSignature("tools/reconc/bin/hook grok-stop .", nil),
			owned:     true,
		},
		{
			name:      "shell form with deny fallback",
			signature: commandSignature(`tools/reconc/bin/hook grok-pre-tool-use . || printf '%s\n' '{"decision":"deny"}'`, nil),
			owned:     true,
		},
		{
			name:      "renamed wrapper stays a modified reconc entry",
			signature: commandSignature("tools/reconc/bin/hook-custom", []interface{}{"claude-stop", "."}),
			owned:     true,
		},
		{
			name:      "reconc binary runtime route",
			signature: commandSignature("reconc hook runtime claude-stop .", nil),
			owned:     true,
		},
		{
			name:      "user hook that only names the wrapper in an argument",
			signature: commandSignature("/bin/echo", []interface{}{"our gate runs tools/reconc/bin/hook, do not remove"}),
			owned:     false,
		},
		{
			name:      "user hook that only echoes the wrapper path",
			signature: commandSignature(`echo "see tools/reconc/bin/hook for the managed gate"`, nil),
			owned:     false,
		},
		{
			name:      "unrelated user hook",
			signature: commandSignature("npm test", nil),
			owned:     false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := reconcCommandOwned(tc.signature); got != tc.owned {
				t.Fatalf("reconcCommandOwned(%q) = %v, want %v", tc.signature, got, tc.owned)
			}
		})
	}
}

// The limit behind the repository is a number and nothing else.
func TestOwnershipOfACommandWithALimit(t *testing.T) {
	for limit, owned := range map[string]bool{"600": true, "30": true, "$(id)": false, "600; id": false, "": false, "123456": false, "6 0": false} {
		if got := reconcCommandOwned(commandSignature(shellRuntimeCommand(".", "codex-stop", limit), nil)); got != owned {
			t.Errorf("limit %q: owned %t, want %t", limit, got, owned)
		}
	}
	if !reconcCommandOwned(commandSignature(shellRuntimeCommand(".", "codex-stop"), nil)) {
		t.Error("the command of an earlier setup is not recognized")
	}
}

// TestReconcOwnershipSurvivesEveryGeneratedEntry is the regression guard for
// the narrowing: losing ownership of a generated entry would duplicate managed
// hooks on every reinstall, which is worse than the false positive above.
func TestReconcOwnershipSurvivesEveryGeneratedEntry(t *testing.T) {
	checked := 0
	for _, platform := range Platforms() {
		artifact, err := Generate(platform.Kind)
		if err != nil {
			continue
		}
		for _, entry := range generatedHookEntries(t, artifact.Content) {
			if !hookEntryContainsReconcInvocation(entry) {
				t.Fatalf("%s generated an entry that is no longer recognised as Reconc-owned: %#v", platform.Kind, entry)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("no generated hook entries were inspected")
	}
}

// generatedHookEntries collects the entry objects from both generated shapes:
// a flat event map and the nested hooks.events map.
func generatedHookEntries(t *testing.T, content string) []map[string]interface{} {
	t.Helper()
	var document map[string]interface{}
	if err := json.Unmarshal([]byte(content), &document); err != nil {
		return nil
	}
	hooks, _ := document["hooks"].(map[string]interface{})
	if hooks == nil {
		return nil
	}
	eventMaps := []map[string]interface{}{hooks}
	if nested, ok := hooks["events"].(map[string]interface{}); ok {
		eventMaps = append(eventMaps, nested)
	}
	entries := []map[string]interface{}{}
	for _, events := range eventMaps {
		for _, raw := range events {
			group, ok := raw.([]interface{})
			if !ok {
				continue
			}
			for _, item := range group {
				entry, ok := item.(map[string]interface{})
				if !ok {
					continue
				}
				if _, direct := entry["command"].(string); direct {
					entries = append(entries, entry)
					continue
				}
				nested, _ := entry["hooks"].([]interface{})
				for _, rawHook := range nested {
					hook, _ := rawHook.(map[string]interface{})
					if _, nestedCommand := hook["command"].(string); nestedCommand {
						entries = append(entries, entry)
						break
					}
				}
			}
		}
	}
	return entries
}

// TestMissingRuntimeEventsMatchesCompleteRouteTokens proves a route that is a
// prefix of another route is still reported as missing. Thirteen registered
// routes are prefixes of a sibling, for example claude-stop of
// claude-stop-failure.
func TestMissingRuntimeEventsMatchesCompleteRouteTokens(t *testing.T) {
	prefixes := map[string]string{}
	for _, platform := range Platforms() {
		for _, capability := range platform.Capabilities {
			for _, binding := range capability.Bindings {
				if binding.RuntimeEvent == "" || binding.Compatibility {
					continue
				}
				for _, other := range platform.Capabilities {
					for _, otherBinding := range other.Bindings {
						route := otherBinding.RuntimeEvent
						if route == binding.RuntimeEvent || route == "" {
							continue
						}
						if strings.HasPrefix(route, binding.RuntimeEvent) {
							prefixes[binding.RuntimeEvent] = route
						}
					}
				}
			}
		}
	}
	if len(prefixes) == 0 {
		t.Skip("no prefix-colliding routes are registered")
	}
	for _, platform := range Platforms() {
		for short, long := range prefixes {
			if !platformHasRoute(platform, short) {
				continue
			}
			// An artifact that carries only the longer route must still report
			// the shorter one as missing.
			content := `{"hooks":{"X":[{"command":"tools/reconc/bin/hook ` + long + ` ."}]}}`
			missing := missingRuntimeEvents(platform, content)
			found := false
			for _, event := range missing {
				if event == short {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s: route %q is a prefix of %q and was not reported missing: %v", platform.Kind, short, long, missing)
			}
		}
	}
}

// TestMissingRuntimeEventsAcceptsInstalledRoutes keeps the token match from
// degenerating into "everything is missing".
func TestMissingRuntimeEventsAcceptsInstalledRoutes(t *testing.T) {
	for _, platform := range Platforms() {
		artifact, err := Generate(platform.Kind)
		if err != nil {
			continue
		}
		if missing := missingRuntimeEvents(platform, artifact.Content); len(missing) != 0 {
			t.Fatalf("%s generated artifact reports missing routes: %v", platform.Kind, missing)
		}
	}
}

func platformHasRoute(platform Platform, route string) bool {
	for _, capability := range platform.Capabilities {
		for _, binding := range capability.Bindings {
			if binding.RuntimeEvent == route && !binding.Compatibility {
				return true
			}
		}
	}
	return false
}

// TestContainsRuntimeEventTokenBoundaries pins the token rule directly, so the
// registry-driven test above cannot be the only thing standing between a route
// prefix and a false "installed" report.
func TestContainsRuntimeEventTokenBoundaries(t *testing.T) {
	cases := []struct {
		name    string
		content string
		event   string
		want    bool
	}{
		{name: "quoted json value", content: `{"command":"hook claude-stop ."}`, event: "claude-stop", want: true},
		{name: "argv element", content: `["claude-stop","."]`, event: "claude-stop", want: true},
		{name: "longer sibling only", content: `{"command":"hook claude-stop-failure ."}`, event: "claude-stop", want: false},
		{name: "prefixed by a word", content: `xclaude-stop`, event: "claude-stop", want: false},
		{name: "underscore neighbour", content: `claude-stop_v2`, event: "claude-stop", want: false},
		{name: "at the very start", content: `claude-stop .`, event: "claude-stop", want: true},
		{name: "at the very end", content: `hook claude-stop`, event: "claude-stop", want: true},
		{name: "both routes present", content: `claude-stop-failure claude-stop`, event: "claude-stop", want: true},
		{name: "absent", content: `{"hooks":{}}`, event: "claude-stop", want: false},
		{name: "empty event", content: `anything`, event: "", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := containsRuntimeEventToken(tc.content, tc.event); got != tc.want {
				t.Fatalf("containsRuntimeEventToken(%q, %q) = %v, want %v", tc.content, tc.event, got, tc.want)
			}
		})
	}
}

// Only the repository and the route of a generated command may differ from the
// template. A quote inside of the repository ends the assignment, and what
// follows it would be a command of the user.
func TestGeneratedCommandsAreOwnedOnlyAsAWhole(t *testing.T) {
	generated := shellRuntimeCommand("${ROOT:-.}", "codex-stop")
	legacy := `sh -lc 'repo="."; exec "$repo/tools/reconc/bin/hook" antigravity-pre-invocation "$repo"'`
	for _, command := range []string{generated, runtimeCommand(".", "cursor-stop"), strings.Replace(runtimeCommand(".", "cursor-stop"), "sh -c", "sh -lc", 1)} {
		if !generatedRuntimeShellCommandOwned(command) {
			t.Errorf("a generated command is not recognized: %s", command)
		}
	}
	if !legacyRepoWrapperCommandOwned(legacy) {
		t.Errorf("a legacy command is not recognized: %s", legacy)
	}
	for _, command := range []string{
		generated + "; echo mine",
		strings.Replace(generated, "codex-stop", "codex-pre-tool-use", 1),
		strings.Replace(generated, "${ROOT:-.}", `a"; echo mine; echo "b`, 1),
	} {
		if generatedRuntimeShellCommandOwned(command) {
			t.Errorf("a changed command counts as generated: %s", command)
		}
	}
	if command := strings.Replace(legacy, `repo="."`, `repo="a"; echo mine; echo "b"`, 1); legacyRepoWrapperCommandOwned(command) {
		t.Errorf("a changed command counts as generated: %s", command)
	}
}
