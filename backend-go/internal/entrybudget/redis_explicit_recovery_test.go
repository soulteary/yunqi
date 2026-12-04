package entrybudget

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestRedisBudgetExplicitRecoverySettlesExpiredPrincipals(t *testing.T) {
	one, two, clients := sharedTestStores(t)
	ctx := t.Context()
	admin := clients()
	t.Cleanup(func() { require.NoError(t, admin.Close()) })
	policyA, policyB := sharedPolicy(), sharedPolicy()
	policyB.PrincipalID = "second-team"
	now := time.Now()
	for _, tc := range []struct {
		id     string
		policy Policy
		held   int64
	}{
		{"team-expired", policyA, 120},
		{"second-expired", policyB, 250},
		{"team-live", policyA, 80},
	} {
		require.NoError(t, one.Start(ctx, tc.policy, tc.id, now))
		require.NoError(t, one.Reserve(ctx, tc.policy, tc.id, sharedQuote(tc.id+".a1", tc.held), now))
	}
	for _, tc := range []struct{ principal, id string }{
		{policyA.PrincipalID, "team-expired"}, {policyB.PrincipalID, "second-expired"},
	} {
		key := one.shared.prefix + "p:" + principalDigest(tc.principal)
		raw, err := admin.Get(ctx, key).Bytes()
		require.NoError(t, err)
		var state sharedState
		require.NoError(t, json.Unmarshal(raw, &state))
		require.Contains(t, state.Requests, tc.id)
		state.Requests[tc.id].LeaseUntil = 1
		adjusted, err := json.Marshal(state)
		require.NoError(t, err)
		require.NoError(t, admin.Set(ctx, key, adjusted, 0).Err())
	}

	require.NoError(t, two.RecoverExpired(ctx, now))
	for _, tc := range []struct {
		id, principal string
		charged       int64
	}{
		{"team-expired", policyA.PrincipalID, 120},
		{"second-expired", policyB.PrincipalID, 250},
	} {
		raw, err := admin.Get(ctx, one.shared.archiveKey(tc.id)).Bytes()
		require.NoError(t, err, "explicit recovery did not settle %s", tc.id)
		var archived sharedRequest
		require.NoError(t, json.Unmarshal(raw, &archived))
		require.Equal(t, tc.principal, archived.Record.PrincipalID)
		require.Equal(t, "settled", archived.Record.Status)
		require.Equal(t, "reservation_lease_expired", archived.Record.Reason)
		require.Equal(t, tc.charged, archived.Record.ChargedNanoUSD)
		require.Zero(t, archived.Record.HeldNanoUSD)
	}
	_, err := admin.Get(ctx, one.shared.archiveKey("team-live")).Result()
	require.ErrorIs(t, err, redis.Nil)
	require.NoError(t, two.RecoverExpired(ctx, now))

	a, err := one.Snapshot(ctx, policyA, now)
	require.NoError(t, err)
	require.EqualValues(t, 120, a.Spent)
	require.EqualValues(t, 80, a.Reserved)
	b, err := one.Snapshot(ctx, policyB, now)
	require.NoError(t, err)
	require.EqualValues(t, 250, b.Spent)
	require.Zero(t, b.Reserved)
	entries, err := two.Requests(ctx, policyA.PrincipalID, 0)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	states := make(map[string]string)
	for _, entry := range entries {
		states[entry.ID] = entry.Status
	}
	require.Equal(t, map[string]string{"team-expired": "settled", "team-live": "pending"}, states)
}
