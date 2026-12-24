package actionledger

import (
	"context"
	"errors"
	"testing"

	"reconc.dev/reconc/internal/action"
)

// The chain must not depend on how its events were grouped.
func TestStoreAppendAllBuildsTheSameChainAsSingleAppends(t *testing.T) {
	single, grouped := newLedgerStoreFixture(t), newLedgerStoreFixture(t)
	for _, fixture := range []*ledgerStoreFixture{single, grouped} {
		var events []Record
		for _, record := range successfulBudgetLifecycle() {
			events = append(events, fixture.bindRecord(record))
		}
		if fixture == single {
			for _, event := range events {
				if _, err := fixture.store.Append(context.Background(), event); err != nil {
					t.Fatal(err)
				}
			}
			continue
		}
		for start := 0; start < len(events); start += 4 {
			group := events[start:min(start+4, len(events))]
			sealed, err := fixture.store.AppendAll(context.Background(), group)
			if err != nil || len(sealed) != len(group) {
				t.Fatalf("AppendAll() = %d records, %v; want %d", len(sealed), err, len(group))
			}
		}
	}
	first, firstReport, err := single.store.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	second, secondReport, err := grouped.store.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != len(second) || firstReport != secondReport || !secondReport.CallsComplete {
		t.Fatalf("grouped ledger = %#v, want %#v", secondReport, firstReport)
	}
	for index := range first {
		if first[index].Event != second[index].Event || first[index].Sequence != second[index].Sequence {
			t.Fatalf("record %d differs: %v and %v", index, first[index].Event, second[index].Event)
		}
	}
}

func TestStoreAppendAllKeepsNothingOfARefusedGroup(t *testing.T) {
	fixture := newLedgerStoreFixture(t)
	fixture.append(t, EventRequestAccepted)
	group := []Record{fixture.record(EventPreDecision), fixture.record(EventRequestAccepted)}
	if _, err := fixture.store.AppendAll(context.Background(), group); err == nil {
		t.Fatal("a repeated request acceptance was recorded")
	}
	records, report, err := fixture.store.Snapshot(context.Background())
	if err != nil || len(records) != 1 || report.Integrity != StatusVerified {
		t.Fatalf("ledger after a refused group = %d records, %#v, %v", len(records), report, err)
	}
}

// A crash after the group reached the file and before the detached head moved
// must recover all of its events.
func TestStoreRecoversAnInterruptedGroup(t *testing.T) {
	fixture := newLedgerStoreFixture(t)
	fixture.append(t, EventRequestAccepted)
	publish := fixture.store.publishHead
	fixture.store.publishHead = func(string, []byte) error { return errors.New("disk is gone") }
	dispatch := fixture.record(EventDownstreamDispatch)
	dispatch.Dispatch.ReservationIdentity = "absent"
	group := []Record{fixture.record(EventPreDecision), dispatch}
	if _, err := fixture.store.AppendAll(context.Background(), group); ErrorCode(err) != action.ReasonLedgerUnavailable {
		t.Fatalf("interrupted group = %v", err)
	}
	fixture.store.publishHead = publish
	if err := fixture.store.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	records, report, err := fixture.store.Snapshot(context.Background())
	if err != nil || len(records) != 3 || report.Integrity != StatusVerified {
		t.Fatalf("recovered group = %d records, %#v, %v", len(records), report, err)
	}
}
