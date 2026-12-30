package agentsession

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"strings"
)

// CodexParentSession returns the session a native child works for, or "". A payload
// loses it when NormalizeCodexPayload gives the child its own identity.
func CodexParentSession(body []byte) string {
	var envelope struct {
		SessionID string `json:"session_id"`
		AgentID   string `json:"agent_id"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.AgentID == "" || envelope.AgentID == envelope.SessionID {
		return ""
	}
	return envelope.SessionID
}

// linkParentSession records which session a child agent works for, once its first
// event has given it a state. Every later event would record it as well.
func linkParentSession(root string, body []byte, parent string) {
	payload, err := ParsePayload(body)
	if err != nil {
		return
	}
	state, err := observeSessionStateResolved(root, payload.SessionID)
	if err != nil || state == nil || state.ParentSession == parent {
		return
	}
	_, _ = mutateSessionStateResolved(root, payload.SessionID, func(state SessionState) SessionState {
		state.ParentSession = parent
		return state
	})
}

// NormalizeCodexPayload separates a native child's evidence before any tool or
// MCP normalization. Codex's session_id is shared by the root and descendants;
// agent_id is the concrete child thread identity. Root and legacy payloads
// without child metadata retain their existing session contract.
func NormalizeCodexPayload(event string, body []byte) ([]byte, error) {
	var raw map[string]json.RawMessage
	if err := jsonv2.Unmarshal(body, &raw); err != nil || raw == nil {
		return nil, fmt.Errorf("invalid Codex hook envelope")
	}
	agent, hasAgent := raw["agent_id"]
	if !hasAgent {
		var nativeEvent string
		if err := jsonv2.Unmarshal(raw["hook_event_name"], &nativeEvent); err == nil &&
			(nativeEvent == "SubagentStart" || nativeEvent == "SubagentStop") {
			return nil, fmt.Errorf("native Codex child lifecycle requires agent_id")
		}
		return NormalizeCodexLifecyclePayload(event, body)
	}
	for _, field := range []string{"session_id", "agent_id"} {
		var id string
		if err := jsonv2.Unmarshal(raw[field], &id); err != nil || id == "" || strings.TrimSpace(id) != id {
			return nil, fmt.Errorf("invalid Codex %s", field)
		}
	}
	raw["session_id"] = agent
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("normalize Codex child identity: %w", err)
	}
	return NormalizeCodexLifecyclePayload(event, encoded)
}
