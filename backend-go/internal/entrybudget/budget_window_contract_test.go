package entrybudget

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBudgetCalendarWindowsFollowTheConfiguredTimezone(t *testing.T) {
	const zone = "America/New_York"
	now := time.Date(2026, time.March, 8, 12, 0, 0, 0, time.UTC)
	for _, scenario := range []struct {
		period string
		start  string
		end    string
	}{
		{"day", "2026-03-08T05:00:00Z", "2026-03-09T04:00:00Z"},
		{"week", "2026-03-02T05:00:00Z", "2026-03-09T04:00:00Z"},
		{"month", "2026-03-01T05:00:00Z", "2026-04-01T04:00:00Z"},
	} {
		t.Run(scenario.period, func(t *testing.T) {
			policy := Policy{Period: scenario.period, Timezone: zone}
			window, err := policy.Window(now)
			require.NoError(t, err)
			require.Equal(t, scenario.start, time.Unix(window.Start, 0).UTC().Format(time.RFC3339))
			require.Equal(t, scenario.end, time.Unix(window.End, 0).UTC().Format(time.RFC3339))
		})
	}
	_, err := (Policy{Period: "day", Timezone: "Invalid/TestZone"}).Window(now)
	require.Error(t, err)
	_, err = (Policy{Period: "quarter", Timezone: "UTC"}).Window(now)
	require.ErrorContains(t, err, "invalid budget period")
}

func TestBudgetRollingSnapshotExpiresSettledChargesWithoutChangingHistory(t *testing.T) {
	store := testStore(t)
	policy := testPolicy(t, 100, 100)
	policy.Period = "rolling"
	policy.RollingSeconds = int64(time.Hour / time.Second)
	now := time.Date(2026, time.March, 8, 12, 0, 0, 0, time.UTC)
	ctx := t.Context()

	before, err := store.Snapshot(ctx, policy, now)
	require.NoError(t, err)
	require.Zero(t, before.Spent)
	require.Equal(t, now.Add(-time.Hour).Unix(), before.Start)
	require.Equal(t, now.Unix(), before.End)
	require.NoError(t, store.Start(ctx, policy, "fixture-first", now))
	require.NoError(t, store.Reserve(ctx, policy, "fixture-first", quote("fixture-attempt", 85), now))
	require.NoError(t, store.Finalize(ctx, "fixture-first", "completed", now))

	current, err := store.Snapshot(ctx, policy, now.Add(30*time.Minute))
	require.NoError(t, err)
	require.EqualValues(t, 85, current.Spent)
	require.Zero(t, current.Reserved)
	require.NoError(t, store.Start(ctx, policy, "fixture-next", now.Add(30*time.Minute)))
	require.ErrorIs(t, store.Reserve(ctx, policy, "fixture-next", quote("fixture-retry", 20), now.Add(30*time.Minute)), ErrQuota)
	require.NoError(t, store.Finalize(ctx, "fixture-next", "denied", now.Add(30*time.Minute)))

	later := now.Add(time.Hour + time.Second)
	expired, err := store.Snapshot(ctx, policy, later)
	require.NoError(t, err)
	require.Zero(t, expired.Spent)
	require.Zero(t, expired.Reserved)
	history, err := store.Requests(ctx, policy.PrincipalID, 10)
	require.NoError(t, err)
	require.Len(t, history, 2)
	require.Equal(t, "fixture-first", history[1].ID)
	require.EqualValues(t, 85, history[1].ChargedNanoUSD)
}

func TestBudgetQuoteReplayRejectsChangedPriceOrCapturedPolicy(t *testing.T) {
	store := testStore(t)
	policy := testPolicy(t, 100, 50)
	now := time.Unix(800, 0)
	ctx := t.Context()
	require.NoError(t, store.Start(ctx, policy, "fixture-request", now))
	original := quote("fixture-quote", 30)
	require.NoError(t, store.Reserve(ctx, policy, "fixture-request", original, now))
	require.NoError(t, store.Reserve(ctx, policy, "fixture-request", original, now))

	changed := original
	changed.PricingVersion = "new-version"
	require.ErrorIs(t, store.Reserve(ctx, policy, "fixture-request", changed, now), ErrUnavailable)
	replacedPolicy := policy
	replacedPolicy.RequestCapNanoUSD = 80
	require.ErrorIs(t, store.Reserve(ctx, replacedPolicy, "fixture-request", quote("other-attempt", 10), now), ErrClosed)
	require.ErrorIs(t, store.Reserve(ctx, policy, "fixture-request", quote("over-request-cap", 21), now), ErrQuota)

	snapshot, err := store.Snapshot(ctx, policy, now)
	require.NoError(t, err)
	require.EqualValues(t, 30, snapshot.Reserved)
	attempts, err := store.Attempts(ctx, "fixture-request")
	require.NoError(t, err)
	require.Len(t, attempts, 1)
	require.Equal(t, original.PricingVersion, attempts[0].PricingVersion)
	require.Equal(t, original.Pricing, attempts[0].Pricing)
}

func TestBudgetPricingConversionRoundsUpAndRejectsNonfiniteAmounts(t *testing.T) {
	got, err := FromUSD(0.0000000001)
	require.NoError(t, err)
	require.EqualValues(t, 1, got)
	for _, invalid := range []float64{math.NaN(), math.Inf(1), -1, float64(MaxAmount)} {
		_, err := FromUSD(invalid)
		require.ErrorIs(t, err, ErrPricing)
	}
	require.Equal(t, "-0.000000001", FormatUSD(-1))
}
