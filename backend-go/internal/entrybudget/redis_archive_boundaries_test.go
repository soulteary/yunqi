package entrybudget

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRedisBudgetPreservesAttemptMetadataInArchiveAcrossNodes(t *testing.T) {
	writer, reader, clients := sharedTestStores(t)
	ctx := t.Context()
	policy := sharedPolicy()
	now := time.Now()
	const request = "fixture-archive"
	require.NoError(t, writer.Start(ctx, policy, request, now))
	for _, id := range []string{"fixture-z", "fixture-a"} {
		require.NoError(t, writer.Reserve(ctx, policy, request, sharedQuote(id, 21), now))
	}
	usage := json.RawMessage(`{"input_tokens":2,"output_tokens":3}`)
	zero := int64(0)
	require.NoError(t, writer.CompleteAccounting(ctx, request, "fixture-z", &zero, "no_billable_usage", "provider", usage))
	oversized := json.RawMessage(`"` + strings.Repeat("x", 128<<10) + `"`)
	require.ErrorIs(t, writer.CompleteAccounting(ctx, request, "fixture-a", nil, "invalid", "provider", oversized), ErrPricing)
	require.NoError(t, writer.CompleteAccounting(ctx, request, "fixture-a", nil, "usage_unavailable", "unknown", nil))
	require.NoError(t, writer.Finalize(ctx, request, "", now))

	admin := clients()
	t.Cleanup(func() { require.NoError(t, admin.Close()) })
	archiveKey := writer.shared.archiveKey(request)
	first, err := admin.Get(ctx, archiveKey).Result()
	require.NoError(t, err)
	require.NoError(t, reader.CompleteAccounting(ctx, request, "fixture-a", &zero, "late_provider_usage", "provider", usage))
	require.Equal(t, first, admin.Get(ctx, archiveKey).Val())

	records, err := reader.Attempts(ctx, request)
	require.NoError(t, err)
	require.Len(t, records, 2)
	require.Equal(t, "fixture-a", records[0].ID)
	require.Equal(t, "unknown", records[0].UsageSource)
	require.Equal(t, "usage_unavailable", records[0].Reason)
	require.Equal(t, "conservative", records[0].Status)
	require.EqualValues(t, 21, records[0].ChargedNanoUSD)
	require.JSONEq(t, "{}", string(records[0].BillingUsage))
	require.Equal(t, "fixture-z", records[1].ID)
	require.Equal(t, "released", records[1].Status)
	require.Zero(t, records[1].ChargedNanoUSD)
	require.JSONEq(t, string(usage), string(records[1].BillingUsage))

	require.NoError(t, writer.Start(ctx, policy, "fixture-active", now))
	history, err := reader.Requests(ctx, policy.PrincipalID, 0)
	require.NoError(t, err)
	require.Len(t, history, 2)
	byID := make(map[string]RequestRecord, len(history))
	for _, record := range history {
		byID[record.ID] = record
	}
	require.Equal(t, "pending", byID["fixture-active"].Status)
	require.Equal(t, "settled", byID[request].Status)
	require.Equal(t, "conservative_usage_unavailable", byID[request].Reason)
	require.EqualValues(t, 21, byID[request].ChargedNanoUSD)
	owned, err := reader.RequestOwned(ctx, request, "fixture-other-principal")
	require.NoError(t, err)
	require.False(t, owned)
	owned, err = reader.RequestOwned(ctx, "fixture-missing", policy.PrincipalID)
	require.NoError(t, err)
	require.False(t, owned)
}

func TestRedisBudgetArchiveReadsRejectMissingAndInconsistentRecords(t *testing.T) {
	writer, reader, clients := sharedTestStores(t)
	ctx := t.Context()
	policy := sharedPolicy()
	now := time.Now()
	const id = "fixture-archived-no-upstream"
	require.NoError(t, writer.Start(ctx, policy, id, now))
	require.NoError(t, writer.Finalize(ctx, id, "", now))
	admin := clients()
	t.Cleanup(func() { require.NoError(t, admin.Close()) })
	key := writer.shared.archiveKey(id)
	original, err := admin.Get(ctx, key).Bytes()
	require.NoError(t, err)
	initial, err := reader.Requests(ctx, policy.PrincipalID, 1)
	require.NoError(t, err)
	require.Len(t, initial, 1)
	require.Equal(t, "no_upstream_call", initial[0].Reason)

	for _, test := range []struct{ name, body string }{
		{name: "missing"},
		{name: "malformed", body: "{"},
		{name: "unknown record", body: `{"record":{"requestId":"fixture-other","principalId":"fixture-other"}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.body == "" {
				require.NoError(t, admin.Del(ctx, key).Err())
			} else {
				require.NoError(t, admin.Set(ctx, key, test.body, 0).Err())
			}
			_, err := reader.Requests(ctx, policy.PrincipalID, 1)
			require.ErrorIs(t, err, ErrUnavailable)
			_, err = reader.Attempts(ctx, id)
			require.ErrorIs(t, err, ErrUnavailable)
			owned, err := reader.RequestOwned(ctx, id, policy.PrincipalID)
			require.ErrorIs(t, err, ErrUnavailable)
			require.False(t, owned)
		})
	}
	require.NoError(t, admin.Set(ctx, key, original, 0).Err())
	recovered, err := reader.Requests(ctx, policy.PrincipalID, 1)
	require.NoError(t, err)
	require.Equal(t, initial, recovered)
}

func TestRedisBudgetSettlementKeepsActiveHoldWhenArchiveConflicts(t *testing.T) {
	writer, reader, clients := sharedTestStores(t)
	ctx := t.Context()
	policy := sharedPolicy()
	now := time.Now()
	const request = "fixture-archive-conflict"
	require.NoError(t, writer.Start(ctx, policy, request, now))
	require.NoError(t, writer.Reserve(ctx, policy, request, sharedQuote("fixture-conflict-attempt", 31), now))
	admin := clients()
	t.Cleanup(func() { require.NoError(t, admin.Close()) })
	const conflict = "fixture archive that must remain untouched"
	key := writer.shared.archiveKey(request)
	require.NoError(t, admin.Set(ctx, key, conflict, 0).Err())
	require.ErrorIs(t, writer.Finalize(ctx, request, "", now), ErrUnavailable)
	require.Equal(t, conflict, admin.Get(ctx, key).Val())
	snapshot, err := reader.Snapshot(ctx, policy, now)
	require.NoError(t, err)
	require.EqualValues(t, 31, snapshot.Reserved)
	require.Zero(t, snapshot.Spent)

	require.NoError(t, admin.Del(ctx, key).Err())
	require.NoError(t, writer.Finalize(ctx, request, "", now))
	snapshot, err = reader.Snapshot(ctx, policy, now)
	require.NoError(t, err)
	require.Zero(t, snapshot.Reserved)
	require.EqualValues(t, 31, snapshot.Spent)
}
