package autopilot

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type benchmarkReportLog struct {
	mu       sync.Mutex
	messages strings.Builder
}

func (b *benchmarkReportLog) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.messages.Write(data)
}

func (b *benchmarkReportLog) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.messages.String()
}

func TestBenchmarkReportingLogsMissingEvidenceAndSortedScores(t *testing.T) {
	store, err := NewModelProfileStoreWithDB(newTestDB(t))
	require.NoError(t, err)
	resolver := NewModelResolver(store, nil)
	require.Nil(t, GenerateBenchmarkSelectionReport(resolver, ""))
	require.Nil(t, GenerateBenchmarkSelectionReport(nil, "fixture-pool"))

	recorded := &benchmarkReportLog{}
	previous := log.Writer()
	log.SetOutput(recorded)
	t.Cleanup(func() { log.SetOutput(previous) })
	LogBenchmarkSelectionReport(nil)
	LogBenchmarkSelectionReport(&BenchmarkModelSelectionReport{})
	require.NotContains(t, recorded.String(), "[BenchmarkSelectionReport]")
	LogBenchmarkSelectionReport(&BenchmarkModelSelectionReport{
		GeneratedAt: time.Date(2026, time.July, 1, 0, 0, 0, 0, time.UTC),
		PoolSize:    2,
		Scenarios: []BenchmarkReportScenario{
			{Name: "fixture unavailable", Row: BenchmarkReportRow{Anomaly: "no_eligible_after_floor"}},
			{Name: "fixture selected", Row: BenchmarkReportRow{
				SelectedModel: "fixture-model", CostUSD: 0.5, QualityTier: "standard",
				Anomaly: "missed_better_model", BetterOptions: []string{"fixture-alternative"},
				ScoreBreakdown: map[string]float64{"quality_score": 0.4, "cost_score": 2},
				TopCandidates:  []TopCandidateRow{{Model: "fixture-model", CostUSD: 0.5}},
			}},
		},
	})
	output := recorded.String()
	require.Contains(t, output, "generated_at=2026-07-01T00:00:00Z pool=2 scenarios=2")
	require.Contains(t, output, "fixture unavailable")
	require.Contains(t, output, "无满足能力下界的候选")
	require.Contains(t, output, "selected=fixture-model effort=-")
	require.Contains(t, output, "cost_score=2.000 quality_score=0.400")
	require.Contains(t, output, "bench_evidence=none ANOMALY=missed_better_model better_options=[fixture-alternative]")
	require.Contains(t, output, "top5:")
}

func TestBenchmarkReportingLimitsAlternativesAndKeepsUnknownCostExplicit(t *testing.T) {
	selected := rankedModelCandidate{
		profile:        ModelProfile{ModelID: "fixture-selected", QualityTier: QualityTierNormal},
		benchmarkScore: 40, benchmarkKnown: true, normalizedPublicCostUSD: 2, publicCostKnown: true,
		qualityRank: qualityTierRank(QualityTierNormal),
	}
	ranked := []rankedModelCandidate{selected}
	for item := 7; item >= 1; item-- {
		ranked = append(ranked, rankedModelCandidate{
			profile:        ModelProfile{ModelID: fmt.Sprintf("fixture-option-%d", item), QualityTier: QualityTierPremium},
			benchmarkScore: 95, benchmarkKnown: true, qualityRank: qualityTierRank(QualityTierPremium),
		})
	}
	options := findBetterOptions(ranked, selected.profile.ModelID, CostPrefQualityFirst)
	require.Len(t, options, benchmarkReportMaxBetterOptions)
	require.Equal(t, "fixture-option-1(bench=95.00,cost=unknown)", options[0])
	require.Equal(t, "fixture-option-5(bench=95.00,cost=unknown)", options[4])
	require.Nil(t, findBetterOptions(ranked, "fixture-missing", CostPrefQualityFirst))

	best := ranked[1]
	best.sameFamily = true
	best.publicCostKnown, best.normalizedPublicCostUSD = true, 2
	best.evidenceQualityTier = QualityTierNormal
	row := BenchmarkReportRow{ScoreBreakdown: make(map[string]float64)}
	fillBenchmarkReportRow(&row, best, CostPrefQualityFirst)
	require.Equal(t, string(QualityTierNormal), row.QualityTier)
	require.Equal(t, 0.5, row.ScoreBreakdown["cost_score"])
	require.Equal(t, float64(1), row.ScoreBreakdown["same_family"])
	candidates := buildTopCandidates(ranked, CapabilityFloor{}, CostPrefQualityFirst, 1, 2)
	require.Len(t, candidates, 2)
	require.Equal(t, ranked[1].profile.ModelID, candidates[0].Model)
	require.True(t, candidates[0].BenchmarkKnown)
}
