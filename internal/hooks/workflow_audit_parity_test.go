package hooks

import (
	"bytes"
	"os"
	"strconv"
	"testing"
)

// The portable audit asks `reconc hook status` for routes and timeouts, so the
// only thing that can drift is the set of hosts it asks about.
func TestPortableWorkflowAuditCoversEveryRepositoryHost(t *testing.T) {
	audit, err := os.ReadFile("../../harness/template/audits/agent_hooks.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, platform := range RepositoryAgentPlatforms() {
		if !bytes.Contains(audit, []byte(strconv.Quote(platform.Kind))) {
			t.Errorf("portable agent-hooks audit does not cover %s", platform.Kind)
		}
	}
}
