package actionledger

import (
	"bytes"
	"context"
	"os"
	"testing"

	"reconc.dev/reconc/internal/action"
)

func twoLedgerStores(t *testing.T) (*ledgerStoreFixture, *ledgerStoreFixture) {
	t.Helper()
	first := newLedgerStoreFixture(t)
	appendTerminalBenchmarkCall(t, first, 1)
	other, err := OpenStore(first.storage)
	if err != nil {
		t.Fatal(err)
	}
	second := *first
	second.store = other
	return first, &second
}

// Two gateways of one repository take turns. Each one must follow the other
// without verifying the complete history again, and must know its calls.
func TestStoreFollowsAnotherGatewayThroughItsCheckpoint(t *testing.T) {
	first, second := twoLedgerStores(t)
	for index := 2; index < 12; index += 2 {
		appendTerminalBenchmarkCall(t, second, index)
		if _, terminal, ok := first.store.adoptCheckpointLocked(); !ok {
			t.Fatal("the other gateway's checkpoint was not adopted")
		} else if _, known := terminal[benchmarkCallID(index)]; !known {
			t.Fatal("a call completed by the other gateway is unknown")
		}
		appendTerminalBenchmarkCall(t, first, index+1)
	}
	reused := first.record(EventRequestAccepted)
	bindBenchmarkCall(first, &reused, 10)
	if _, err := first.store.Append(context.Background(), reused); ErrorCode(err) != action.ReasonLedgerCorrupt {
		t.Fatalf("event after the other gateway's terminal event = %v", err)
	}
	report, err := second.store.Verify(context.Background())
	if err != nil || report.Integrity != StatusVerified || !report.CallsComplete || report.RecordCount != 22 {
		t.Fatalf("shared ledger = %#v, %v", report, err)
	}
}

func TestStoreAdoptsNoCheckpointForChangedHistory(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, *ledgerStoreFixture)
	}{
		{name: "history rewritten under its old time stamp", mutate: func(t *testing.T, fixture *ledgerStoreFixture) {
			body, err := os.ReadFile(fixture.store.livePath)
			if err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(fixture.store.livePath)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.Replace(body, []byte("release-operator"), []byte("hostile-operator"), 1)
			if err := os.WriteFile(fixture.store.livePath, body, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(fixture.store.livePath, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "forged checkpoint", mutate: func(t *testing.T, fixture *ledgerStoreFixture) {
			body, err := os.ReadFile(fixture.store.checkpointPath)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.Replace(body, []byte(`"terminal_call_count":2`), []byte(`"terminal_call_count":3`), 1)
			if err := os.WriteFile(fixture.store.checkpointPath, body, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			first, second := twoLedgerStores(t)
			appendTerminalBenchmarkCall(t, second, 2)
			test.mutate(t, first)
			if _, _, ok := first.store.adoptCheckpointLocked(); ok {
				t.Fatal("a checkpoint of changed history was adopted")
			}
		})
	}
}
