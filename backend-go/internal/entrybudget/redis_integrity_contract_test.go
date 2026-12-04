package entrybudget

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestRedisBudgetRefusesInconsistentPrincipalRecordsWithoutWriting(t *testing.T) {
	for _, scenario := range []struct {
		name   string
		damage func(*sharedState)
	}{
		{"unsupported version", func(state *sharedState) { state.Version = 2 }},
		{"missing request collection", func(state *sharedState) { state.Requests = nil }},
		{"negative cycle balance", func(state *sharedState) {
			for _, cycle := range state.Cycles {
				cycle.Spent = -1
			}
		}},
		{"request identity mismatch", func(state *sharedState) { state.Requests["fixture"].Record.ID = "different" }},
		{"missing request cycle", func(state *sharedState) { clear(state.Cycles) }},
		{"negative attempt hold", func(state *sharedState) { state.Requests["fixture"].Attempts["quoted"].Held = -1 }},
		{"request hold mismatch", func(state *sharedState) { state.Requests["fixture"].Record.HeldNanoUSD++ }},
		{"cycle hold mismatch", func(state *sharedState) {
			for _, cycle := range state.Cycles {
				cycle.Reserved++
			}
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			writer, observer, newClient := sharedTestStores(t)
			admin := newClient()
			t.Cleanup(func() { require.NoError(t, admin.Close()) })
			ctx := context.Background()
			policy := sharedPolicy()
			now := time.Now()
			require.NoError(t, writer.Start(ctx, policy, "fixture", now))
			require.NoError(t, writer.Reserve(ctx, policy, "fixture", sharedQuote("quoted", 200), now))
			principalKey := writer.shared.prefix + "p:" + principalDigest(policy.PrincipalID)
			before, err := admin.Get(ctx, principalKey).Bytes()
			require.NoError(t, err)
			var state sharedState
			require.NoError(t, json.Unmarshal(before, &state))
			scenario.damage(&state)
			corrupted, err := json.Marshal(state)
			require.NoError(t, err)
			require.NoError(t, admin.Set(ctx, principalKey, corrupted, 0).Err())

			require.ErrorIs(t, observer.Start(ctx, policy, "must-not-be-indexed", now), ErrUnavailable)
			require.ErrorIs(t, observer.Finalize(ctx, "fixture", "must-not-settle", now), ErrUnavailable)
			after, err := admin.Get(ctx, principalKey).Bytes()
			require.NoError(t, err)
			require.Equal(t, corrupted, after)
			require.ErrorIs(t, admin.HGet(ctx, writer.shared.prefix+"requests", "must-not-be-indexed").Err(), redis.Nil)
			require.Zero(t, admin.Exists(ctx, writer.shared.archiveKey("fixture")).Val())
		})
	}
}

func TestRedisBudgetRefusesIncompleteRollingChargeRecords(t *testing.T) {
	for _, entry := range []string{"missing", "malformed"} {
		t.Run(entry, func(t *testing.T) {
			writer, observer, newClient := sharedTestStores(t)
			admin := newClient()
			t.Cleanup(func() { require.NoError(t, admin.Close()) })
			ctx := context.Background()
			policy := sharedPolicy()
			policy.Period = "rolling"
			policy.RollingSeconds = 3600
			require.NoError(t, writer.Start(ctx, policy, "fixture", time.Now()))
			now, err := admin.Time(ctx).Result()
			require.NoError(t, err)
			principalKey := writer.shared.prefix + "p:" + principalDigest(policy.PrincipalID)
			second := strconv.FormatInt(now.Unix(), 10)
			require.NoError(t, admin.ZAdd(ctx, principalKey+":rolling-index", redis.Z{Score: float64(now.Unix()), Member: second}).Err())
			if entry == "malformed" {
				require.NoError(t, admin.HSet(ctx, principalKey+":rolling", second, "invalid balance").Err())
			}
			before, err := admin.Get(ctx, principalKey).Bytes()
			require.NoError(t, err)
			require.ErrorIs(t, observer.Reserve(ctx, policy, "fixture", sharedQuote("quoted", 100), now), ErrUnavailable)
			after, err := admin.Get(ctx, principalKey).Bytes()
			require.NoError(t, err)
			require.Equal(t, before, after)
		})
	}
}
