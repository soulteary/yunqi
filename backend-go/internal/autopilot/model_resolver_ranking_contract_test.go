package autopilot

import (
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestModelResolverRankingRespectsRequestCostPreference(t *testing.T) {
	class := TaskClass("worker")
	cfg := config.Config{AutopilotRouting: config.DefaultAutopilotRoutingConfig()}
	cfg.AutopilotRouting.CostPreference.Mode = string(CostPrefBalanced)
	resolver := newTestResolverWithConfig(t, nil, cfg)
	cheap := rankedModelCandidate{
		normalizedCandidateID: "cheap", qualityRank: 2, publicCostKnown: true, normalizedPublicCostUSD: 1,
		latencyKnown: true, latencyMs: 150,
	}
	fast := rankedModelCandidate{
		normalizedCandidateID: "fast", qualityRank: 2, publicCostKnown: true, normalizedPublicCostUSD: 5,
		latencyKnown: true, latencyMs: 30,
	}
	for _, tt := range []struct {
		name, override string
		mode           CostPreferenceMode
		prefersCheap   bool
	}{
		{"request cost before latency", string(CostPrefCostFirst), CostPrefCostFirst, true},
		{"balanced public prices before latency", string(CostPrefBalanced), CostPrefBalanced, true},
		{"quality first uses latency before public prices", string(CostPrefQualityFirst), CostPrefQualityFirst, false},
		{"unknown request override uses configured mode", "unknown-cost-preference", CostPrefBalanced, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mode := resolver.modelCostPreferenceMode(CapabilityFloor{TaskClass: class, CostPreferenceOverride: tt.override})
			require.Equal(t, tt.mode, mode)
			require.Equal(t, tt.prefersCheap, betterRankedModel(cheap, fast, mode))
			require.Equal(t, !tt.prefersCheap, betterRankedModel(fast, cheap, mode))
		})
	}

	fast.latencyKnown = false
	require.True(t, betterRankedModel(cheap, fast, CostPrefQualityFirst))
	fast.latencyKnown, fast.latencyMs = true, cheap.latencyMs
	require.True(t, betterRankedModel(cheap, fast, CostPrefQualityFirst))
}

func TestModelResolverCostBandKeepsComparableHigherQualityAndFallsBackBelowTarget(t *testing.T) {
	high := qualityTierRank(QualityTierHigh)
	premium := qualityTierRank(QualityTierPremium)
	baseline := rankedModelCandidate{normalizedCandidateID: "target", qualityRank: high, providerCostKnown: true, providerCostMultiplier: 2, providerCostSource: "provider-a"}
	comparable := rankedModelCandidate{normalizedCandidateID: "higher-comparable", qualityRank: premium, providerCostKnown: true, providerCostMultiplier: 1, providerCostSource: "provider-a"}
	differentSource := comparable
	differentSource.normalizedCandidateID, differentSource.providerCostSource = "different-source", "provider-b"
	tooExpensive := comparable
	tooExpensive.normalizedCandidateID, tooExpensive.providerCostMultiplier = "higher-cost", 3
	require.Equal(t, []rankedModelCandidate{baseline, comparable},
		selectQualityBenefitBand([]rankedModelCandidate{baseline, comparable, differentSource, tooExpensive}, QualityTierHigh))

	lower := rankedModelCandidate{normalizedCandidateID: "lower-quality", qualityRank: high - 1}
	require.Equal(t, []rankedModelCandidate{baseline},
		selectQualityBenefitBand([]rankedModelCandidate{lower, baseline}, QualityTierPremium))
}

func TestModelResolverRecognizesTierOnlyInputAndOutputPrices(t *testing.T) {
	const tiered, unpriced = "fixture-tiered", "fixture-unpriced"
	capabilities := map[string]config.UpstreamModelCapability{
		tiered:   {Pricing: &config.ModelPricing{Tiers: []config.ModelPricingTier{{InputCacheMissPrice: floatPtr(1), OutputPrice: floatPtr(2)}}}},
		unpriced: {Pricing: &config.ModelPricing{Tiers: []config.ModelPricingTier{{InputTokensAbove: 0}}}},
	}
	value, known := normalizedModelCostUSD(tiered, nil, capabilities)
	require.True(t, known)
	require.Equal(t, float64(3), value)
	value, known = normalizedModelCostUSD(unpriced, nil, capabilities)
	require.False(t, known)
	require.Zero(t, value)
}
