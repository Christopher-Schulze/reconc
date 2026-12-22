package hooks

import (
	"encoding/json"
	"testing"
)

// Codex and Grok run the tool after a hook timeout or crash unless the guarding
// hook asks for the opposite. Stop must not ask for it.
func TestGuardingHooksAskTheirHostToBlockOnFailure(t *testing.T) {
	for _, test := range []struct {
		kind, key string
		want      any
		guarding  map[string]bool
	}{
		{kind: KindCodex, key: "onFailure", want: "block", guarding: map[string]bool{"PreToolUse": true, "PermissionRequest": true}},
		{kind: KindGrok, key: "failClosed", want: true, guarding: map[string]bool{"PreToolUse": true}},
	} {
		artifact, err := Generate(test.kind)
		if err != nil {
			t.Fatal(err)
		}
		var document struct {
			Hooks map[string][]struct {
				Hooks []map[string]any `json:"hooks"`
			} `json:"hooks"`
		}
		if err := json.Unmarshal([]byte(artifact.Content), &document); err != nil {
			t.Fatal(err)
		}
		for event, groups := range document.Hooks {
			for _, group := range groups {
				for _, hook := range group.Hooks {
					value, present := hook[test.key]
					if present != test.guarding[event] || present && value != test.want {
						t.Errorf("%s %s: %s = %v, present %v", test.kind, event, test.key, value, present)
					}
				}
			}
		}
	}
}

// Codex hashes onFailure as part of the approved definition.
func TestCodexDefinitionHashCoversOnFailure(t *testing.T) {
	hash := func(extra string) string {
		var handler map[string]json.RawMessage
		if err := json.Unmarshal([]byte(`{"type":"command","command":"x","timeout":10`+extra+`}`), &handler); err != nil {
			t.Fatal(err)
		}
		value, ok, err := codexHookDefinitionHash("PreToolUse", nil, handler)
		if err != nil || !ok {
			t.Fatalf("hash: ok=%v err=%v", ok, err)
		}
		return value
	}
	// SHA-256 of {"event_name":"pre_tool_use","hooks":[{"async":false,"command":"x","onFailure":"block","timeout":10,"type":"command"}]}
	const want = "sha256:3079d59eadb5579c0fbbe5a9214b10d5f98a23406e27075898c6362f24a3181b"
	if got := hash(`,"onFailure":"block"`); got != want {
		t.Fatalf("hash with onFailure = %s, want %s", got, want)
	}
	if hash("") == want || hash("") != hash(`,"onFailure":null`) {
		t.Fatal("an absent policy must not enter the hash")
	}
}
