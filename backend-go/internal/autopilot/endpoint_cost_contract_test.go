package autopilot

import (
	"math"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestEndpointEffectiveCostRejectsInvalidTermsWithoutTreatingThemAsFree(t *testing.T) {
	now := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	graph, err := config.NewExchangeRateGraph([]config.ExchangeRateQuote{
		{SourceAmount: 1, SourceUnit: "USD", TargetAmount: 5, TargetUnit: "FIX", UpdatedAt: now},
	}, 13, now)
	require.NoError(t, err)
	initial := EffectiveCostInput{
		Graph: graph, ListCostAmount: 10, ListCostUnit: "FIX",
		GroupMultiplier: 0.5, TimeMultiplier: 2, PaymentAmount: 1, PaymentUnit: "USD",
		CreditAmount: 10, CreditUnit: "FIX", KeyUID: "fixture-key", SubscriptionUID: "fixture-subscription",
	}
	for _, test := range []struct {
		name, reason string
		mutate       func(*EffectiveCostInput)
	}{
		{"unknown credit unit", "exchange rate unit not in graph", func(in *EffectiveCostInput) { in.CreditUnit = "FIXTURE-UNKNOWN" }},
		{"invalid group multiplier", "group multiplier must be finite and positive", func(in *EffectiveCostInput) { in.GroupMultiplier = math.NaN() }},
		{"invalid time multiplier", "time multiplier must be finite and positive", func(in *EffectiveCostInput) { in.TimeMultiplier = -1 }},
		{"invalid credit amount", "payment and credit amounts must be finite and positive", func(in *EffectiveCostInput) { in.CreditAmount = 0 }},
		{"missing list cost unit", "list cost amount/unit is missing or invalid", func(in *EffectiveCostInput) { in.ListCostUnit = "" }},
		{"negative list cost", "list cost amount/unit is missing or invalid", func(in *EffectiveCostInput) { in.ListCostAmount = -1 }},
		{"unknown list cost unit", "list cost unit not in exchange rate graph", func(in *EffectiveCostInput) { in.ListCostUnit = "FIXTURE-UNKNOWN" }},
		{"overflowing cost factor", "effective cost is not finite", func(in *EffectiveCostInput) { in.GroupMultiplier = math.MaxFloat64 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := initial
			test.mutate(&input)
			result := ResolveEffectiveCostUSD(input)
			require.False(t, result.OK)
			require.False(t, result.Available)
			require.Equal(t, test.reason, result.Reason)
			require.Equal(t, initial.KeyUID, result.KeyUID)
			require.Equal(t, initial.SubscriptionUID, result.SubscriptionUID)
		})
	}
}

func TestEndpointEffectiveCostInterpretsLegacyListAmountInCreditUnits(t *testing.T) {
	now := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	graph, err := config.NewExchangeRateGraph([]config.ExchangeRateQuote{
		{SourceAmount: 1, SourceUnit: "USD", TargetAmount: 5, TargetUnit: "FIX", UpdatedAt: now},
	}, 13, now)
	require.NoError(t, err)
	for _, test := range []struct {
		unit     string
		priceUSD float64
	}{{"USD", 1}, {"FIX", 0.2}} {
		input := EffectiveCostInput{
			Graph: graph, ListCostUSD: 5, GroupMultiplier: 0.5, TimeMultiplier: 2,
			PaymentAmount: 1, PaymentUnit: "USD", CreditAmount: 5, CreditUnit: test.unit,
		}
		legacy := ResolveEffectiveCostUSD(input)
		require.True(t, legacy.Available)
		require.InDelta(t, 5*test.priceUSD, legacy.ListCostInCreditUSD, 1e-9)
		input.ListCostUSD, input.ListCostAmount, input.ListCostUnit = 0, 5, test.unit
		canonical := ResolveEffectiveCostUSD(input)
		require.Equal(t, canonical, legacy)
		require.InDelta(t, 1, legacy.EffectiveCostUSD, 1e-9)
	}
}

func TestEndpointOriginTierHonorsPresetAliasAndBuiltinFallbacks(t *testing.T) {
	require.Equal(t, OriginTierThird, InferOriginTier("public_benefit"))
	require.Equal(t, OriginTierUnknown, InferOriginTier("fixture-unknown-provider"))
	for _, test := range []struct {
		origin ChannelOriginType
		tier   ChannelOriginTier
	}{
		{OriginOfficialAPI, OriginTierFirst},
		{OriginOfficialTokenPlan, OriginTierFirst},
		{OriginRelay, OriginTierSecond},
		{OriginCommunity, OriginTierThird},
		{OriginLocalRuntime, OriginTierLocal},
		{OriginUnknown, OriginTierUnknown},
	} {
		require.Equal(t, test.tier, inferOriginTierBuiltin(test.origin))
	}
}
