package actionstate

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"reconc.dev/reconc/internal/action"
)

// ErrGatewayActive reports that a running gateway still holds the action
// identity key, so its reservations are live rather than abandoned.
var ErrGatewayActive = errors.New("a Reconc MCP gateway is still running with this Reconc home")

// AcquireRecoveryKey opens an existing identity key exclusively. Every gateway
// holds the same key shared for its whole lifetime, so success proves that no
// gateway which could still settle a reservation is running.
func AcquireRecoveryKey(ctx context.Context, home string) (*IdentityKeyLease, error) {
	directory, err := existingKeyDirectory(home)
	if err != nil {
		return nil, err
	}
	lock, err := acquireFileLock(ctx, filepath.Join(directory, "identity-key.lock"), StateLockTimeout)
	if errors.Is(err, errLockTimeout) {
		return nil, ErrGatewayActive
	}
	if err != nil {
		return nil, err
	}
	key, err := readIdentityKey(filepath.Join(directory, "identity-key.json"))
	if err != nil {
		return nil, errors.Join(err, lock.close())
	}
	return &IdentityKeyLease{Key: key, lock: lock, exclusive: true}, nil
}

// RecoverAbandoned closes every reservation left behind by a gateway that no
// longer runs. The outcome of such a call is unknown, so it keeps its complete
// reserved charge and only its concurrency slot returns. Each step is its own
// crash-recoverable transaction; an interrupted recovery continues on rerun.
func (s *Store) RecoverAbandoned(ctx context.Context) ([]ReservationView, error) {
	if s.keyLease == nil || !s.keyLease.exclusive {
		return nil, stateError(action.ReasonAuthorityUnavailable, "recovery requires the exclusive identity-key lease", nil)
	}
	status, err := s.Status(ctx)
	if err != nil {
		return nil, err
	}
	owners, err := s.reservationOwners(ctx)
	if err != nil {
		return nil, err
	}
	version := status.StateVersion
	for _, owner := range owners {
		authorization, err := NewOwnerAbandonmentAuthorization(s.key, owner, version)
		if err != nil {
			return nil, err
		}
		if version, err = s.MarkOwnerAbandoned(ctx, owner, version, authorization); err != nil {
			return nil, fmt.Errorf("mark abandoned calls: %w", err)
		}
	}
	for _, reservation := range status.Reservations {
		authorization, err := NewReconciliationAuthorization(
			s.key, reservation.Identity, version, OutcomeIndeterminateCommitted, 0,
		)
		if err != nil {
			return nil, err
		}
		version, err = s.ReconcileIndeterminate(ctx, reservation.Identity, version, Reconciliation{
			AuthorizationIdentity: authorization, Outcome: OutcomeIndeterminateCommitted,
		})
		if err != nil {
			return nil, fmt.Errorf("close call %s: %w", reservation.CallID, err)
		}
	}
	return status.Reservations, nil
}

func (s *Store) reservationOwners(ctx context.Context) ([]string, error) {
	var owners []string
	err := s.withReadLock(ctx, func() error {
		state, _, err := s.loadState()
		if err != nil {
			return err
		}
		seen := make(map[string]bool, len(state.Reservations))
		for _, reservation := range state.Reservations {
			if !seen[reservation.OwnerID] {
				seen[reservation.OwnerID] = true
				owners = append(owners, reservation.OwnerID)
			}
		}
		return nil
	})
	return owners, err
}
