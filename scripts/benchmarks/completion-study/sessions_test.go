package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSessionCountsHoldNumbersOnly(t *testing.T) {
	counts, err := countSessions(`note
{
 "from": "` + marker + `", "hosts": [
  {"host": "claude", "path": "` + marker + `", "completed": {"total": 12, "passed": 9, "unknown": 3, "` + marker + `": 1}},
  {"host": "codex", "completed": {"total": 4, "stale": 4}}],
 "left_out": {"partial": 2, "` + marker + `": 5}}
`)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(counts)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), marker) || counts.Hosts[0].Evidence["passed"] != 9 || counts.Hosts[1].Host != "other" || counts.Hosts[1].Evidence["stale"] != 4 || counts.LeftOut["partial"] != 2 {
		t.Fatalf("%s", body)
	}
	if _, err := countSessions("{\n\"hosts\": [{\"host\": \"" + marker + "\"}]}"); err == nil || strings.Contains(err.Error(), marker) {
		t.Fatalf("an unknown host was accepted: %v", err)
	}
}
