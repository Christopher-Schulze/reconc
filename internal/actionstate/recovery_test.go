package actionstate

import (
	"context"
	"errors"
	"testing"

	"reconc.dev/reconc/internal/action"
)

func TestRecoverAbandonedReturnsConcurrencyAndKeepsTheReservedCharge(t *testing.T) {
	limits := action.BudgetLimits{CallCount: 10, ResultBytes: 1000, Concurrent: 2}
	fixture := newStoreFixture(t, []action.Budget{storeBudget("calls", limits, action.BudgetResetNever)})
	fixture.reserve(t, fixture.issuedCallID(t, "r"))
	_, dispatched := fixture.reserve(t, fixture.issuedCallID(t, "s"))
	if _, err := fixture.store.MarkDispatched(
		context.Background(), dispatched.Reservation.Identity, dispatched.Snapshot.StateVersion,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.RecoverAbandoned(context.Background()); err == nil {
		t.Fatal("a shared gateway lease authorized recovery")
	}
	if _, err := AcquireRecoveryKey(context.Background(), fixture.home); !errors.Is(err, ErrGatewayActive) {
		t.Fatalf("recovery lease beside a running gateway = %v", err)
	}
	if err := fixture.lease.Close(); err != nil {
		t.Fatal(err)
	}

	lease, err := AcquireRecoveryKey(context.Background(), fixture.home)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	store, err := OpenStore(StoreOptions{
		Home: fixture.home, Repository: fixture.repository, KeyLease: lease, Clock: fixture.clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	closed, err := store.RecoverAbandoned(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(closed) != 2 {
		t.Fatalf("closed calls = %#v", closed)
	}
	status, err := store.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	budget := status.Budgets[0]
	if status.LiveReservations != 0 || status.TerminalCallCount != 2 || budget.Reserved != (action.BudgetUsage{}) ||
		budget.Consumed.CallCount != 2 || budget.Consumed.ResultBytes == 0 || budget.Consumed.Concurrent != 0 {
		t.Fatalf("recovered status = %#v", status)
	}
	again, err := store.RecoverAbandoned(context.Background())
	if err != nil || len(again) != 0 {
		t.Fatalf("second recovery = %#v, %v", again, err)
	}
}
