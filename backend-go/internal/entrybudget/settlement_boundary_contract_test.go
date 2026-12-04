package entrybudget

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBudgetRejectedPricingAndPolicyChangesPreserveOriginalHold(t *testing.T) {
	for _, backend := range []struct {
		name string
		open func(*testing.T) *Store
	}{
		{"sqlite", testStore},
		{"redis", func(t *testing.T) *Store { store, _, _ := sharedTestStores(t); return store }},
	} {
		t.Run(backend.name, func(t *testing.T) {
			store := backend.open(t)
			policy := testPolicy(t, 100, 80)
			ctx := t.Context()
			now := time.Now().UTC()
			require.NoError(t, store.Start(ctx, policy, "fixture-request", now))
			require.Error(t, store.Start(ctx, policy, "fixture-request", now))
			initial := quote("fixture-attempt", 40)
			require.NoError(t, store.Reserve(ctx, policy, "fixture-request", initial, now))
			updatedPolicy := policy
			updatedPolicy.RequestCapNanoUSD = 90
			require.ErrorIs(t, store.Reserve(ctx, updatedPolicy, "fixture-request", quote("new-attempt", 10), now), ErrClosed)
			conflicting := initial
			conflicting.PricingVersion = "other-pricing-version"
			require.ErrorIs(t, store.Reserve(ctx, policy, "fixture-request", conflicting, now), ErrUnavailable)
			invalid := quote("invalid-quote", 12)
			invalid.Pricing = json.RawMessage(`{`)
			require.ErrorIs(t, store.Reserve(ctx, policy, "fixture-request", invalid, now), ErrPricing)
			negative := int64(-1)
			require.ErrorIs(t, store.CompleteAccounting(ctx, "fixture-request", initial.ID, &negative, "invalid", "provider", json.RawMessage(`{}`)), ErrPricing)
			require.ErrorIs(t, store.CompleteAccounting(ctx, "fixture-request", initial.ID, nil, "invalid", "estimated", json.RawMessage(`{}`)), ErrPricing)
			require.Error(t, store.CompleteAccounting(ctx, "fixture-request", "missing-attempt", nil, "missing", "provider", json.RawMessage(`{}`)))
			snapshot, err := store.Snapshot(ctx, policy, now)
			require.NoError(t, err)
			require.EqualValues(t, 40, snapshot.Reserved)
			require.Zero(t, snapshot.Spent)

			actual := int64(21)
			require.NoError(t, store.CompleteAccounting(ctx, "fixture-request", initial.ID, &actual, "captured", "provider", json.RawMessage(`{"input":17}`)))
			require.NoError(t, store.Finalize(ctx, "fixture-request", "complete", now))
			require.Error(t, store.Heartbeat(ctx, "fixture-request", now))
			require.ErrorIs(t, store.Reserve(ctx, policy, "fixture-request", quote("late-attempt", 10), now), ErrClosed)
			settled, err := store.Snapshot(ctx, policy, now)
			require.NoError(t, err)
			require.Zero(t, settled.Reserved)
			require.Equal(t, actual, settled.Spent)
			records, err := store.Attempts(ctx, "fixture-request")
			require.NoError(t, err)
			require.Len(t, records, 1)
			require.Equal(t, initial.PricingVersion, records[0].PricingVersion)
			require.Equal(t, actual, records[0].ChargedNanoUSD)
			require.JSONEq(t, `{"input":17}`, string(records[0].BillingUsage))
		})
	}
}

func TestBudgetManagerUnavailableStorageAndLifecycleErrors(t *testing.T) {
	capacity := testPolicy(t, 100, 100)
	ctx := t.Context()
	notDirectory := filepath.Join(t.TempDir(), "regular-file")
	require.NoError(t, os.WriteFile(notDirectory, []byte("fixture"), 0600))
	unavailable := NewManager(filepath.Join(notDirectory, "budget.db"))
	t.Cleanup(func() { require.NoError(t, unavailable.Close()) })
	missing, err := unavailable.Start(ctx, capacity, "fixture-request")
	require.ErrorIs(t, err, ErrUnavailable)
	require.Nil(t, missing)

	manager := NewManager(filepath.Join(t.TempDir(), "budget.db"))
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	invalid := capacity
	invalid.PrincipalID = ""
	invalidSession, err := manager.Start(ctx, invalid, "invalid-policy")
	require.Error(t, err)
	require.Nil(t, invalidSession)
	session, err := manager.Start(ctx, capacity, "fixture-request")
	require.NoError(t, err)
	require.Same(t, session, FromContext(WithSession(ctx, session)))
	duplicate, err := manager.Start(ctx, capacity, "fixture-request")
	require.ErrorIs(t, err, ErrUnavailable)
	require.Nil(t, duplicate)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	attempt, err := session.Begin(cancelled, quote("cancelled", 10))
	require.Error(t, err)
	require.Nil(t, attempt)
	session.ParentDone()
	require.NoError(t, manager.Close())
	closed, err := manager.Store()
	require.ErrorIs(t, err, ErrUnavailable)
	require.Nil(t, closed)
}
