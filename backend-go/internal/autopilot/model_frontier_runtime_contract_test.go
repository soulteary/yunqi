package autopilot

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestModelFrontierRuntimeReportsMeasuredPriceAndProviderMultiplierOnSameAxis(t *testing.T) {
	fast := makeFrontierCandidate("fixture-fast", 2, 0.65, 78, 12)
	fast.providerCostKnown, fast.providerCostMultiplier = true, 1.5
	fast.effort, fast.effortDecided, fast.measuredCostUSD = EffortMedium, true, 4
	accurate := makeFrontierCandidate("fixture-accurate", 3, 0.8, 87, 20)
	accurate.providerCostKnown, accurate.providerCostMultiplier = true, 2
	accurate.effort, accurate.effortDecided, accurate.measuredCostUSD = EffortHigh, true, 5

	points := buildFrontierPoints([]rankedModelCandidate{fast, accurate}, CapabilityFloor{}, CostPreferenceMode("fixture-invalid"))
	require.Len(t, points, 2)
	require.EqualValues(t, 6_000_000, points[0].Cost.Estimated)
	require.EqualValues(t, 10_000_000, points[1].Cost.Estimated)
	for _, point := range points {
		require.Equal(t, frontierCostScopeUSDProvider, point.Cost.ScopeID)
		require.Equal(t, "registry_pricing_x_provider_multiplier_x_measured_effort_cost", point.Cost.Source)
		require.Equal(t, frontierQualityWeights[CostPrefBalanced].Benchmark, point.BenchScale)
	}
	require.Equal(t, frontierQualityScore(fast, CostPrefBalanced), points[0].QualityScore)

	accurate.measuredCostUSD = math.NaN()
	points = buildFrontierPoints([]rankedModelCandidate{fast, accurate}, CapabilityFloor{}, CostPrefBalanced)
	require.EqualValues(t, 21_600_000, points[0].Cost.Estimated)
	require.EqualValues(t, 60_000_000, points[1].Cost.Estimated)
	require.Equal(t, "registry_pricing_x_provider_multiplier", points[0].Cost.Source)
	require.Equal(t, "registry_pricing_x_provider_multiplier", points[1].Cost.Source)
}

func TestModelFrontierRuntimeTiesUseMeasuredEvidenceBeforePointEstimate(t *testing.T) {
	first := makeFrontierCandidate("fixture-first", 2, 0.55, 80, 3)
	second := makeFrontierCandidate("fixture-measured", 2, 0.65, 80, 3)
	ranked := []rankedModelCandidate{first, second}
	points := []FrontierPoint{
		{CandidateID: "0", QualityScore: 0.66, Cost: CostEvidence{Estimated: 3_000_000}},
		{CandidateID: "1", QualityScore: 0.64, Cost: CostEvidence{Estimated: 3_000_000}},
	}
	require.Equal(t, 1, pickFrontierQualityFirstPoint(points, ranked))
	ranked[1].measuredQualityScore = ranked[0].measuredQualityScore
	points[1].QualityScore = 0.70
	require.Equal(t, 1, pickFrontierQualityFirstPoint(points, ranked))
	points[1].QualityScore = points[0].QualityScore
	require.Equal(t, 0, pickFrontierQualityFirstPoint([]FrontierPoint{points[1], points[0]}, ranked))
}

func TestModelFrontierRuntimeStableCostChoiceDoesNotPayForExtraQualityAfterBenefitCap(t *testing.T) {
	first := makeFrontierCandidate("fixture-same-model", 2, 0.53, 73, 4)
	alternative := makeFrontierCandidate("fixture-cheaper", 2, 0.51, 70, 2)
	third := makeFrontierCandidate("fixture-same-cheaper", 2, 0.59, 73, 3)
	first.sameFamily, third.sameFamily = true, true
	ranked := []rankedModelCandidate{first, alternative, third}
	points := []FrontierPoint{
		{CandidateID: "0", QualityScore: 0.70, Cost: CostEvidence{Estimated: 4_000_000}},
		{CandidateID: "1", QualityScore: 0.60, Cost: CostEvidence{Estimated: 2_000_000}},
		{CandidateID: "2", QualityScore: 0.67, Cost: CostEvidence{Estimated: 3_000_000}},
	}
	require.Equal(t, 2, pickBenefitCappedFrontierPoint(points, ranked))
	points[2].Cost.Estimated = 4_000_000
	ranked[2].normalizedCandidateID = "fixture-a"
	ranked[0].normalizedCandidateID = "fixture-z"
	require.Equal(t, 2, pickBenefitCappedFrontierPoint(points, ranked))
	require.Equal(t, 2, pickBenefitCappedFrontierPoint([]FrontierPoint{points[1], points[2], points[0]}, ranked))
}
