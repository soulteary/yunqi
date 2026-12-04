package autopilot

import (
	"testing"

	"github.com/soulteary/yunqi/internal/config"
)

func TestInterpolateEffortEvidenceUsesTheNearestSameSourceMeasurements(t *testing.T) {
	measurements := []config.ModelBenchmarkEvidence{
		{Domain: "coding", Benchmark: "fixture-alpha", Effort: "off", RawValue: 95},
		{Domain: "coding", Benchmark: "fixture-alpha", Effort: "low", RawValue: 40},
		{Domain: "coding", Benchmark: "fixture-alpha", Effort: "high", RawValue: 80},
		{Domain: "coding", Benchmark: "fixture-alpha", Effort: "max", RawValue: 99},
		{Domain: "coding", Benchmark: "fixture-beta", Effort: "low", RawValue: 30},
		{Domain: "coding", Benchmark: "fixture-beta", Effort: "low", RawValue: 20},
		{Domain: "coding", Benchmark: "fixture-beta", Effort: "high", RawValue: 70},
		{Domain: "reasoning", Benchmark: "fixture-beta", Effort: "low", RawValue: 99},
		{Domain: "coding", Benchmark: "fixture-beta", Effort: "unrated", RawValue: 99},
	}
	accept := func(evidence config.ModelBenchmarkEvidence) bool { return evidence.Domain == "coding" }
	transform := func(raw float64) float64 { return raw/2 + 10 }

	score, ok := interpolateEffortEvidence(measurements, EffortMedium, accept, transform)
	// The nearest transformed measurements give 40 from alpha and 35 from beta.
	if !ok || score != 35 {
		t.Errorf("medium score = %f, found=%t, want the lower estimate of 35", score, ok)
	}
}

func TestInterpolateEffortEvidenceRequiresOneBenchmarkOnBothSides(t *testing.T) {
	measurements := []config.ModelBenchmarkEvidence{
		{Benchmark: "fixture-alpha", Effort: "low", RawValue: 35},
		{Benchmark: "fixture-beta", Effort: "high", RawValue: 70},
	}
	accept := func(config.ModelBenchmarkEvidence) bool { return true }
	transform := func(raw float64) float64 { return raw }
	for _, level := range []EffortLevel{EffortMedium, "unknown"} {
		if score, ok := interpolateEffortEvidence(measurements, level, accept, transform); ok {
			t.Errorf("effort %q score = %f, want no bracketing measurements", level, score)
		}
	}
}
