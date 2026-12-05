package autopilot

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestModelResolverRuntimeEnumeratesQualifiedRoutesBeforeApplyingFanout(t *testing.T) {
	const channel, kind = "ch_test", "messages"
	top := makeEffortProfile("fixture-top-quality", ModelFamilyOpenAI, QualityTierHigh, 100_000,
		true, 100, true, []EffortLevel{EffortLow})
	normal := makeEffortProfile("fixture-normal-quality", ModelFamilyOpenAI, QualityTierNormal, 100_000,
		true, 100, true, []EffortLevel{EffortLow})
	tooShort := makeEffortProfile("fixture-short-context", ModelFamilyOpenAI, QualityTierPremium, 24_000,
		true, 100, true, []EffortLevel{EffortLow})
	unavailable := top
	unavailable.ModelID, unavailable.ProbeSuccess = "fixture-unprobed", false
	resolver := newTestResolver(t, []ModelProfile{tooShort, normal, unavailable, top})

	floor := CapabilityFloor{MinContextTokens: 50_000, MinQualityTier: QualityTierPremium}
	eligible := resolver.ResolveModelsAnyEndpointWithFloor(top.ModelID, channel, kind, floor, 0)
	require.Len(t, eligible, 2)
	require.Equal(t, top.ModelID, eligible[0].profile.ModelID)
	require.Equal(t, normal.ModelID, eligible[1].profile.ModelID)
	limited := resolver.ResolveModelsAnyEndpointWithFloor(top.ModelID, channel, kind, floor, 1)
	require.Len(t, limited, 1)
	require.Equal(t, top.ModelID, limited[0].profile.ModelID)
	require.Empty(t, resolver.ResolveModelsAnyEndpointWithFloor(top.ModelID, "fixture-unknown-channel", kind, floor, 0))

	floor.MinContextTokens = 500_000
	require.Empty(t, resolver.ResolveModelsAnyEndpointWithFloor(top.ModelID, channel, kind, floor, 0))
}

func TestModelResolverRuntimePreservesRequestCostOverrideAndExplicitPresetLimits(t *testing.T) {
	preset := &ScenarioPreset{CostPreference: string(CostPrefCostFirst), EffortFloor: EffortLow, EffortCeil: EffortMedium,
		QualityBenefitCap: QualityTierHigh, HasBenefitCap: true}
	profile := RequestProfile{
		ScenarioPreset: preset, ContextNeed: 60_000,
		ClientEffortExplicit: true, ClientEffort: EffortMedium, CostPreferenceOverride: string(CostPrefQualityFirst),
	}
	require.Empty(t, BuildCapabilityFloorFromRequestProfile(nil))
	floor := BuildCapabilityFloorFromRequestProfile(&profile)
	require.Equal(t, 60_000, floor.MinContextTokens)
	require.Equal(t, EffortLow, floor.EffortFloor)
	require.Equal(t, EffortMedium, floor.EffortCeil)
	require.Equal(t, EffortMedium, floor.PinnedEffort)
	require.Equal(t, QualityTierHigh, floor.QualityBenefitCap)
	require.Equal(t, string(CostPrefQualityFirst), floor.CostPreferenceOverride)
	profile.CostPreferenceOverride = ""
	require.Equal(t, string(CostPrefCostFirst), BuildCapabilityFloorFromRequestProfile(&profile).CostPreferenceOverride)
}

func TestModelResolverRuntimeFallbackUsesProviderPriorityOnlyForComparableEvidence(t *testing.T) {
	first := makeFrontierCandidate("fixture-first", 2, 0.55, 85, 4)
	second := makeFrontierCandidate("fixture-second", 2, 0.55, 71, 8)
	first.providerModelQualityPriority, second.providerModelQualityPriority = 2, 5
	first.providerModelQualityComparable, second.providerModelQualityComparable = true, true
	require.True(t, betterRankedModel(second, first, CostPrefBalanced))
	require.False(t, betterRankedModel(first, second, CostPrefBalanced))
	first.providerModelQualityComparable = false
	require.True(t, betterRankedModel(first, second, CostPrefBalanced))

	first.providerCostKnown, first.providerCostMultiplier = true, 1.25
	second.providerCostKnown, second.providerCostMultiplier = true, 1.5
	require.True(t, betterRankedModel(first, second, CostPrefCostFirst))
	require.False(t, betterRankedModel(second, first, CostPrefCostFirst))
}
