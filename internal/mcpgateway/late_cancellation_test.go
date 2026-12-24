package mcpgateway

import (
	"context"
	"encoding/json"
	"testing"

	"reconc.dev/reconc/internal/actionledger"
)

// answerThenCancel is a downstream whose caller cancels as the answer arrives.
type answerThenCancel struct {
	Downstream
	cancel context.CancelFunc
}

func (d *answerThenCancel) CallTool(ctx context.Context, name string, arguments json.RawMessage, progress ProgressSink) (CallResult, error) {
	result, err := d.Downstream.CallTool(ctx, name, arguments, progress)
	d.cancel()
	return result, err
}

// The server answered, so the call has an outcome. Its reservation and its
// ledger lifecycle must end although the caller is gone.
func TestGatewaySettlesAnAnsweredCallAfterItsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wrapHarnessDownstream = func(downstream Downstream) Downstream {
		return &answerThenCancel{Downstream: downstream, cancel: cancel}
	}
	t.Cleanup(func() { wrapHarnessDownstream = nil })
	harness, _ := newDispatchConflictHarness(t)
	gateway := harness.gateway
	contract, generation, exists := gateway.tool("echo")
	if !exists {
		t.Fatal("echo contract missing")
	}
	callID, err := gateway.state.NewCallID()
	if err != nil {
		t.Fatal(err)
	}
	call, response := gateway.prepareCall(
		ctx, upstreamWireCall{id: json.RawMessage(`1`), params: json.RawMessage(`{"name":"echo","arguments":{"value":"v"}}`)},
		contract, generation, callID, json.RawMessage(`{"value":"v"}`), nil, gatewayProtocolCurrent,
	)
	if call == nil {
		t.Fatalf("call was not prepared: %+v", response)
	}
	if _, err := gateway.executeCall(ctx, ctx, call); err != nil {
		t.Fatal(err)
	}
	status, err := gateway.state.Status(context.Background())
	if err != nil || status.LiveReservations != 0 {
		t.Fatalf("answered call keeps %d reservation(s), %v", status.LiveReservations, err)
	}
	_, report, err := gateway.ledger.Snapshot(context.Background())
	if err != nil || !report.CallsComplete || report.Integrity != actionledger.StatusVerified {
		t.Fatalf("ledger of the answered call = %+v, %v", report, err)
	}
}
