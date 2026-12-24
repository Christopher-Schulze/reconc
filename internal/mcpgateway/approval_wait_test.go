package mcpgateway

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"testing"
	"time"

	"reconc.dev/reconc/internal/action"
)

// An authority may think longer than the call timeout, and its decision must
// leave the approved call its own complete time.
func TestLegacyApprovalWaitIsNotPartOfTheCallTimeout(t *testing.T) {
	const callTimeout = 3 * time.Second
	for _, phase := range []action.Phase{action.PhasePreCall, action.PhasePostResult} {
		t.Run(string(phase), func(t *testing.T) {
			paths := prepareRawFixture(t, "normal", true)
			privateKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x71}, ed25519.SeedSize))
			registry := writeGatewayApprovalRegistry(t, privateKey.Public().(ed25519.PublicKey))
			plan, evaluator := testGatewayApprovalPlan(t, phase)
			harness := newRawGatewayHarnessWithOptions(t, plan, evaluator, rawGatewayOptions{
				approvalAuthorities: registry, approvalPolicyID: "post-result-policy", callTimeout: callTimeout,
			})
			initializeRawGateway(t, harness, gatewayProtocolLegacy)
			harness.notify(t, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{"value":"approved"}}}`)
			elicitation := harness.readResponse(t)
			var params struct {
				Message string `json:"message"`
			}
			if err := json.Unmarshal(elicitation.Params, &params); err != nil || params.Message == "" {
				t.Fatalf("elicitation = %s, %v", elicitation.Params, err)
			}
			time.Sleep(callTimeout + 500*time.Millisecond)
			response, err := json.Marshal(map[string]any{
				"jsonrpc": "2.0", "id": elicitation.ID,
				"result": map[string]any{
					"action":  "accept",
					"content": map[string]string{"receipt": signRawApproval(t, params.Message, privateKey)},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			sent := make(chan struct{})
			go func() { defer close(sent); harness.notify(t, string(response)) }()
			answer := harness.readResponse(t)
			for answer.Method != "" { // The gateway may cancel its own elicitation.
				answer = harness.readResponse(t)
			}
			<-sent
			if result := decodeRawToolResult(t, answer); result.IsError || rawResultText(result) != "hello" {
				t.Fatalf("approved call = %s", answer.Result)
			}
			assertInvocationCount(t, paths.invocations, "1\n")
		})
	}
}
