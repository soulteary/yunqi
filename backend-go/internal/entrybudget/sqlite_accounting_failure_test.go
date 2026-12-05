package entrybudget

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSQLiteBudgetRetriesWithoutPartialAccountingAfterWriteFailure(t *testing.T) {
	for _, test := range []struct {
		name, trigger string
	}{
		{name: "reserve attempt snapshot", trigger: "BEFORE INSERT ON budget_attempts"},
		{name: "reserve cycle balance", trigger: "BEFORE UPDATE OF reserved ON budget_cycles"},
		{name: "reserve request hold", trigger: "BEFORE UPDATE OF held ON budget_requests"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			store := testStore(t)
			policy := testPolicy(t, 100, 50)
			now := time.Unix(4000, 0)
			const request = "fixture-reservation"
			attempt := quote("fixture-attempt", 17)
			require.NoError(t, store.Start(ctx, policy, request, now))
			unblock := blockSQLiteBudgetWrite(t, store, test.trigger)
			require.ErrorContains(t, store.Reserve(ctx, policy, request, attempt, now), "fixture budget write blocked")
			snapshot, err := store.Snapshot(ctx, policy, now)
			require.NoError(t, err)
			require.Zero(t, snapshot.Reserved)
			records, err := store.Attempts(ctx, request)
			require.NoError(t, err)
			require.Empty(t, records)
			unblock()
			require.NoError(t, store.Reserve(ctx, policy, request, attempt, now))
			snapshot, err = store.Snapshot(ctx, policy, now)
			require.NoError(t, err)
			require.EqualValues(t, 17, snapshot.Reserved)
		})
	}
}

func TestSQLiteBudgetAccountingRollsBackPartialWrites(t *testing.T) {
	for _, test := range []struct {
		name, trigger string
	}{
		{name: "cycle adjustment denied", trigger: "BEFORE UPDATE OF reserved ON budget_cycles"},
		{name: "request adjustment denied", trigger: "BEFORE UPDATE OF held ON budget_requests WHEN OLD.held != NEW.held"},
		{name: "attempt accounting denied", trigger: "BEFORE UPDATE OF charged ON budget_attempts"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			store := testStore(t)
			policy := testPolicy(t, 100, 50)
			now := time.Unix(4000, 0)
			const request, id = "fixture-completion", "fixture-attempt"
			require.NoError(t, store.Start(ctx, policy, request, now))
			require.NoError(t, store.Reserve(ctx, policy, request, quote(id, 17), now))
			unblock := blockSQLiteBudgetWrite(t, store, test.trigger)
			actual := int64(23)
			usage := json.RawMessage(`{"input_tokens":12}`)
			require.ErrorContains(t, store.CompleteAccounting(ctx, request, id, &actual, "captured", "provider", usage), "fixture budget write blocked")
			before, err := store.Snapshot(ctx, policy, now)
			require.NoError(t, err)
			require.EqualValues(t, 17, before.Reserved)
			attempts, err := store.Attempts(ctx, request)
			require.NoError(t, err)
			require.Len(t, attempts, 1)
			require.Equal(t, "pending", attempts[0].Status)
			unblock()
			require.NoError(t, store.CompleteAccounting(ctx, request, id, &actual, "captured", "provider", usage))
			after, err := store.Snapshot(ctx, policy, now)
			require.NoError(t, err)
			require.EqualValues(t, actual, after.Reserved)
		})
	}
}

func TestSQLiteBudgetFinalizationRollsBackPartialWrites(t *testing.T) {
	for _, test := range []struct {
		name, trigger string
	}{
		{name: "interrupted usage", trigger: "BEFORE UPDATE OF charged ON budget_attempts"},
		{name: "cycle settlement", trigger: "BEFORE UPDATE OF spent ON budget_cycles"},
		{name: "request settlement", trigger: "BEFORE UPDATE OF status ON budget_requests"},
		{name: "clear attempt hold", trigger: "BEFORE UPDATE OF held ON budget_attempts"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			store := testStore(t)
			policy := testPolicy(t, 100, 50)
			now := time.Unix(4000, 0)
			const request = "fixture-finalization"
			require.NoError(t, store.Start(ctx, policy, request, now))
			require.NoError(t, store.Reserve(ctx, policy, request, quote("fixture-attempt", 17), now))
			unblock := blockSQLiteBudgetWrite(t, store, test.trigger)
			require.ErrorContains(t, store.Finalize(ctx, request, "", now), "fixture budget write blocked")
			before, err := store.Snapshot(ctx, policy, now)
			require.NoError(t, err)
			require.EqualValues(t, 17, before.Reserved)
			require.Zero(t, before.Spent)
			attempts, err := store.Attempts(ctx, request)
			require.NoError(t, err)
			require.Len(t, attempts, 1)
			require.Equal(t, "pending", attempts[0].Status)
			unblock()
			require.NoError(t, store.Finalize(ctx, request, "", now))
			after, err := store.Snapshot(ctx, policy, now)
			require.NoError(t, err)
			require.Zero(t, after.Reserved)
			require.EqualValues(t, 17, after.Spent)
		})
	}
}

func blockSQLiteBudgetWrite(t *testing.T, store *Store, trigger string) func() {
	t.Helper()
	_, err := store.db.ExecContext(t.Context(), "CREATE TRIGGER fixture_block_budget "+trigger+
		" BEGIN SELECT RAISE(ABORT, 'fixture budget write blocked'); END")
	require.NoError(t, err)
	return func() {
		_, err := store.db.ExecContext(context.Background(), "DROP TRIGGER fixture_block_budget")
		require.NoError(t, err)
	}
}
