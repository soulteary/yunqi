package metrics

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
)

func TestUsageCostAndReservationRejectUnbillableResults(t *testing.T) {
	tests := []struct {
		name    string
		pricing config.ModelPricing
		usage   types.Usage
	}{
		{
			name:    "unrecognized currency",
			pricing: config.ModelPricing{Currency: "unsupported", InputCacheMissPrice: floatPtr(1)},
			usage:   types.Usage{InputTokens: 1000000},
		},
		{
			name:    "finite price produces nonfinite total",
			pricing: config.ModelPricing{ImagePrices: []config.ImagePriceRule{{Quality: "high", Price: floatPtr(math.MaxFloat64)}}},
			usage:   types.Usage{ImageUnits: []types.ImageUsage{{Quality: "high", Count: 2}}},
		},
		{
			name:    "negative runtime meter",
			pricing: config.ModelPricing{InputCacheMissPrice: floatPtr(1)},
			usage:   types.Usage{CacheCreation5mInputTokens: -1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cost, costKnown := CalculateUsageCostUSDWithPricingAndStatus(&tt.pricing, &tt.usage)
			reserve, reserveKnown := CalculateUsageReservationUSDWithPricing(&tt.pricing, &tt.usage)
			assert.False(t, costKnown)
			assert.Zero(t, cost)
			assert.False(t, reserveKnown)
			assert.Zero(t, reserve)
		})
	}
}

func TestUsagePricingConflictingReasoningCountsKeepsKnownLowerBound(t *testing.T) {
	pricing := &config.ModelPricing{InputCacheMissPrice: floatPtr(1), OutputPrice: floatPtr(5), ReasoningOutputPrice: floatPtr(2)}
	for _, tt := range []struct {
		name, protocol, raw string
		want                float64
		complete            bool
	}{
		{"reasoning exceeds total output", "responses", `{"output_tokens_details":{"reasoning_tokens":2000000}}`, 3, false},
		{"legacy usage has no reasoning dimension", "claude", `{}`, 6, true},
		{"unrecognized protocol leaves a lower bound", "other", `{"thoughtsTokenCount":1000}`, 3, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			usage := &types.Usage{
				InputTokens: 1000000, OutputTokens: 1000000,
				Provenance: &types.UsageProvenance{Protocol: tt.protocol, RawUsage: json.RawMessage(tt.raw)},
			}
			cost, known := CalculateUsageCostUSDWithPricingAndStatus(pricing, usage)
			assert.Equal(t, tt.complete, known)
			assert.InDelta(t, tt.want, cost, 1e-12)
		})
	}
}

func TestUsageCostAndReservationAgreeOnExplicitCNY(t *testing.T) {
	pricing := &config.ModelPricing{Currency: " cny ", InputCacheMissPrice: floatPtr(6.82)}
	usage := &types.Usage{InputTokens: 1000000}
	cost, known := CalculateUsageCostUSDWithPricingAndStatus(pricing, usage)
	reserve, reservable := CalculateUsageReservationUSDWithPricing(pricing, usage)
	assert.True(t, known)
	assert.True(t, reservable)
	assert.InDelta(t, 6.82*cnyToUSD, cost, 1e-12)
	assert.InDelta(t, cost, reserve, 1e-12)
}
