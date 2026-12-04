package autopilot

import (
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestModelQualityCalibrationUsesComparableCodingEvidence(t *testing.T) {
	aa := func(effort string, score float64) config.ModelBenchmarkEvidence {
		return config.ModelBenchmarkEvidence{Benchmark: "artificial_analysis", Domain: "coding", Metric: "coding_index", Effort: effort, RawValue: score}
	}
	for _, test := range []struct {
		name     string
		evidence []config.ModelBenchmarkEvidence
		score    float64
		class    EvidenceClass
		effort   EffortLevel
	}{
		{"medium evidence", []config.ModelBenchmarkEvidence{aa("medium", 75), aa("high", 95)}, 2.391*75 - 116.007, EvidenceCalibrated, EffortMedium},
		{"same benchmark spans medium", []config.ModelBenchmarkEvidence{aa("low", 70), aa("high", 80)}, 2.391*75 - 116.007, EvidenceInterpolated, EffortMedium},
		{"higher effort only uses the conservative estimate", []config.ModelBenchmarkEvidence{aa("high", 76), aa("max", 80), aa("fictional", 1)}, (2.391*80 - 116.007) / 1.975, EvidenceDeflated, EffortMax},
		{"no comparable evidence", []config.ModelBenchmarkEvidence{{Benchmark: "artificial_analysis", Domain: "math", Metric: "coding_index", Effort: "medium", RawValue: 75}, aa("fictional", 99)}, 0, "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, ok := calibrateArtificialAnalysisEffort(test.evidence)
			require.Equal(t, test.class != "", ok)
			require.InDelta(t, test.score, result.Score, 0.0001)
			require.Equal(t, test.class, result.Class)
			require.Equal(t, test.effort, result.MeasuredEffort)
		})
	}
}

func TestModelQualityDirectScoreAndMissingEvidenceRemainDistinct(t *testing.T) {
	coding := []config.ModelBenchmarkEvidence{
		{Benchmark: "deepswe", Domain: "coding", Metric: "pass_at_1", Effort: "medium", RawValue: 0.61},
		{Benchmark: "codexradar", Domain: "coding", Metric: "mean_reward", Effort: "high", RawValue: 0.67},
		{Benchmark: "artificial_analysis", Domain: "coding", Metric: "coding_index", Effort: "medium", RawValue: 96},
		{Benchmark: "deepswe", Domain: "math", Metric: "pass_at_1", Effort: "medium", RawValue: 0.98},
	}
	require.InDelta(t, 67, directBenchmarkScoreFromEvidence(coding), 0.0001)
	require.Equal(t, -1.0, directBenchmarkScoreFromEvidence(coding[2:]))
	require.Equal(t, -1.0, normalizedCapabilityScore("fixture-no-benchmark-or-alias"))
	result, ok := calibrateBenchmarkEvidence(coding)
	require.True(t, ok)
	require.InDelta(t, 61, result.Score, 0.0001)
	require.Equal(t, EvidenceDirect, result.Class)
	require.Equal(t, EffortMedium, result.MeasuredEffort)
}

func TestModelFamilyQualityPriorKeepsKnownFlagshipAndCompactTiers(t *testing.T) {
	for _, test := range []struct {
		model  string
		family ModelFamily
		tier   QualityTier
	}{
		{"claude-opus-fixture", ModelFamilyClaude, QualityTierPremium},
		{"claude-haiku-fixture", ModelFamilyClaude, QualityTierNormal},
		{"gpt-5.4-mini-fixture", ModelFamilyOpenAI, QualityTierNormal},
		{"gpt-5.3-fixture", ModelFamilyOpenAI, QualityTierHigh},
		{"gemini-pro-fixture", ModelFamilyGemini, QualityTierHigh},
		{"gemini-flash-fixture", ModelFamilyGemini, QualityTierNormal},
		{"deepseek-v4-pro-fixture", ModelFamilyDeepSeek, QualityTierHigh},
		{"mimo-v2.5-pro-fixture", ModelFamilyMiMo, QualityTierHigh},
		{"minimax-m3-fixture", ModelFamilyMiniMax, QualityTierPremium},
		{"qwen-max-fixture", ModelFamilyQwen, QualityTierHigh},
		{"unidentified-fixture", ModelFamilyUnknown, QualityTierLow},
	} {
		t.Run(test.model, func(t *testing.T) {
			require.Equal(t, test.tier, ModelProfileQualityTierFromFamily(test.family, test.model))
		})
	}
}
