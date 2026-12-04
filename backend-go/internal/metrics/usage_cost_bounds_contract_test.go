package metrics

import (
	"encoding/json"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
)

func TestUsageCostPartialEvidencePreservesOnlyKnownLowerBound(t *testing.T) {
	for _, tt := range []struct {
		name    string
		pricing config.ModelPricing
		usage   types.Usage
		known   bool
		cost    float64
	}{
		{"unpriced input retains priced output", config.ModelPricing{OutputPrice: floatPtr(2)}, types.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}, false, 2},
		{"cache split exceeding its total is incomplete", config.ModelPricing{InputCacheMissPrice: floatPtr(1), CacheCreation5mPrice: floatPtr(2)}, types.Usage{InputTokens: 1_000_000, CacheCreationInputTokens: 1, CacheCreation5mInputTokens: 2}, false, 1},
		{"legacy named five-minute cache rule", config.ModelPricing{CacheCreation5mPrice: floatPtr(2)}, types.Usage{CacheCreationInputTokens: 1_000_000, CacheTTL: "5m"}, true, 2},
		{"reasoning subset larger than output", config.ModelPricing{OutputPrice: floatPtr(4), ReasoningOutputPrice: floatPtr(2)}, types.Usage{
			OutputTokens: 1_000_000, Provenance: &types.UsageProvenance{Protocol: "responses", RawUsage: json.RawMessage(`{"output_tokens_details":{"reasoning_tokens":1100000}}`)},
		}, false, 2},
		{"legacy CNY price unit", config.ModelPricing{Unit: "cny_per_1m_tokens", OutputPrice: floatPtr(7)}, types.Usage{OutputTokens: 1_000_000}, true, 7 * cnyToUSD},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cost, known := CalculateUsageCostUSDWithPricingAndStatus(&tt.pricing, &tt.usage)
			require.Equal(t, tt.known, known)
			require.InDelta(t, tt.cost, cost, 1e-9)
		})
	}
}

func TestUsageReservationPricesTotalPromptAndRejectsAmbiguousImages(t *testing.T) {
	base := &config.ModelPricing{InputCacheMissPrice: floatPtr(2), OutputPrice: floatPtr(1)}
	reserved, known := CalculateUsageReservationUSDWithPricing(base, &types.Usage{InputTokens: 100, PromptTokensTotal: 1_000_000})
	require.True(t, known)
	require.Equal(t, float64(2), reserved)
	image := types.Usage{ImageUnits: []types.ImageUsage{{Count: 2, Quality: "high", Size: "1024x1024"}}}
	imagePrices := &config.ModelPricing{ImagePrices: []config.ImagePriceRule{
		{Quality: "high", Price: floatPtr(.03)}, {Size: "1024x1024", Price: floatPtr(.04)},
	}}
	cost, known := CalculateUsageCostUSDWithPricingAndStatus(imagePrices, &image)
	require.False(t, known)
	require.Zero(t, cost)
	reserved, known = CalculateUsageReservationUSDWithPricing(imagePrices, &image)
	require.False(t, known)
	require.Zero(t, reserved)
	imagePrices.ImagePrices = append(imagePrices.ImagePrices, config.ImagePriceRule{Quality: "high", Size: "1024x1024", Price: floatPtr(.05)})
	cost, known = CalculateUsageCostUSDWithPricingAndStatus(imagePrices, &image)
	require.True(t, known)
	require.InDelta(t, .1, cost, 1e-9)
	reserved, known = CalculateUsageReservationUSDWithPricing(imagePrices, &image)
	require.True(t, known)
	require.InDelta(t, cost, reserved, 1e-9)
}

func TestUsagePricingRejectsInvalidMeterValuesWithoutReturningACharge(t *testing.T) {
	pricing := &config.ModelPricing{InputCacheMissPrice: floatPtr(1), OutputPrice: floatPtr(2)}
	for _, tt := range []struct {
		name  string
		usage types.Usage
	}{
		{"too many image dimensions", types.Usage{ImageUnits: make([]types.ImageUsage, 257)}},
		{"negative token usage", types.Usage{InputTokens: -1, OutputTokens: 1}},
		{"invalid image count", types.Usage{InputTokens: 1, ImageUnits: []types.ImageUsage{{Count: -1}}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cost, known := CalculateUsageCostUSDWithPricingAndStatus(pricing, &tt.usage)
			require.False(t, known)
			require.Zero(t, cost)
			reserve, known := CalculateUsageReservationUSDWithPricing(pricing, &tt.usage)
			require.False(t, known)
			require.Zero(t, reserve)
		})
	}
}
