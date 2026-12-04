package entrybudget

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBudgetAccountingRejectsInvalidUpdatesWithoutChangingHolds(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	policy := testPolicy(t, 100, 50)
	now := time.Unix(4000, 0)
	attempt := quote("attempt-fixture", 30)
	require.ErrorIs(t, store.Reserve(ctx, policy, "unknown", attempt, now), ErrClosed)
	require.NoError(t, store.Start(ctx, policy, "request-fixture", now))
	require.NoError(t, store.Reserve(ctx, policy, "request-fixture", attempt, now))

	changedPrice := attempt
	changedPrice.PricingVersion = "replaced"
	require.ErrorIs(t, store.Reserve(ctx, policy, "request-fixture", changedPrice, now), ErrUnavailable)
	changedPolicy := policy
	changedPolicy.RequestCapNanoUSD = 90
	require.ErrorIs(t, store.Reserve(ctx, changedPolicy, "request-fixture", quote("policy-changed", 10), now), ErrClosed)
	require.ErrorIs(t, store.Reserve(ctx, policy, "request-fixture", quote("too-large", 21), now), ErrQuota)
	invalidQuote := quote("invalid-price", 5)
	invalidQuote.Pricing = json.RawMessage(`{`)
	require.ErrorIs(t, store.Reserve(ctx, policy, "request-fixture", invalidQuote, now), ErrPricing)

	const requestID = "request-fixture"
	const attemptID = "attempt-fixture"
	negative := int64(-1)
	require.ErrorIs(t, store.CompleteAccounting(ctx, requestID, attemptID, nil, "fixture", "invalid-source", nil), ErrPricing)
	require.ErrorIs(t, store.CompleteAccounting(ctx, requestID, attemptID, nil, "fixture", "provider", json.RawMessage(`{`)), ErrPricing)
	require.ErrorIs(t, store.CompleteAccounting(ctx, requestID, attemptID, &negative, "fixture", "provider", nil), ErrPricing)
	require.Error(t, store.CompleteAccounting(ctx, requestID, "missing-attempt", nil, "fixture", "unknown", nil))
	before, err := store.Snapshot(ctx, policy, now)
	require.NoError(t, err)
	require.EqualValues(t, 30, before.Reserved)
	require.Zero(t, before.Spent)

	charge := int64(40)
	usage := json.RawMessage(`{"input_tokens":3,"output_tokens":2}`)
	require.NoError(t, store.CompleteAccounting(ctx, requestID, attemptID, &charge, "provider_usage", "provider", usage))
	require.NoError(t, store.CompleteAccounting(ctx, requestID, attemptID, &negative, "duplicate", "unknown", nil))
	require.NoError(t, store.Finalize(ctx, requestID, "completed", now))
	after, err := store.Snapshot(ctx, policy, now)
	require.NoError(t, err)
	require.Zero(t, after.Reserved)
	require.EqualValues(t, 40, after.Spent)
	records, err := store.Attempts(ctx, requestID)
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, "provider", records[0].UsageSource)
	require.Equal(t, "provider_usage", records[0].Reason)
	require.JSONEq(t, string(usage), string(records[0].BillingUsage))
}

func TestBudgetPolicyRejectsAmbiguousWindowsAndKeepsValidatedDefaults(t *testing.T) {
	base := Policy{PrincipalID: "budget-fixture", LimitNanoUSD: 40, RequestCapNanoUSD: 20}
	for _, tc := range []struct {
		name string
		edit func(*Policy)
	}{
		{"local timezone", func(p *Policy) { p.Timezone = "Local" }},
		{"unknown timezone", func(p *Policy) { p.Timezone = "Unknown/Fixture" }},
		{"unsupported period", func(p *Policy) { p.Period = "hour" }},
		{"rolling range", func(p *Policy) { p.Period, p.RollingSeconds = "rolling", 31*86400 }},
		{"request expiry", func(p *Policy) { p.MaxRequestSeconds = -1 }},
		{"missing principal", func(p *Policy) { p.PrincipalID = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := base
			tc.edit(&invalid)
			_, err := invalid.Normalize()
			require.Error(t, err)
		})
	}
	normalized, err := base.Normalize()
	require.NoError(t, err)
	require.Equal(t, "month", normalized.Period)
	require.Equal(t, "UTC", normalized.Timezone)
	require.EqualValues(t, 1800, normalized.MaxRequestSeconds)
	normalized.Period = "rolling"
	rolling, err := normalized.Normalize()
	require.NoError(t, err)
	now := time.Unix(100000, 0)
	window, err := rolling.Window(now)
	require.NoError(t, err)
	require.EqualValues(t, now.Unix()-86400, window.Since)
}
