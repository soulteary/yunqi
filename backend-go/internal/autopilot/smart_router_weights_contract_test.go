package autopilot

import (
	"maps"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/scheduler"
)

func TestRouterPreviewAppliesConfiguredWeightsWithoutRecordingATrace(t *testing.T) {
	router, _, traces := newConfiguredWeightRouter(t)
	plan := router.BuildPlanWithOptions(testProfile(), BuildPlanOptions{RecordTrace: false})
	if plan.Mode != RoutingModeDryRun || len(plan.Candidates) == 0 || plan.SelectedChannelUID == "" {
		t.Fatalf("unexpected dry-run plan: %+v", plan)
	}
	weights := plan.Weights
	actual := map[string]float64{
		"quality": weights.WQuality, "stability": weights.WStability, "speed": weights.WSpeed,
		"cost": weights.WCost, "savings": weights.WSavings, "tier_match": weights.WTierMatch,
		"family": weights.WFamily, "provider_quality": weights.WProviderQuality, "domain": weights.WDomain,
	}
	if want := configuredRoutingWeights(); !maps.Equal(actual, want) {
		t.Errorf("dry run configured weights = %v; want %v", actual, want)
	}
	if traces := traces.ListRecent(1); len(traces) != 0 {
		t.Fatalf("side-effect-free preview recorded %d traces", len(traces))
	}
}

func TestRouterLiveTraceReportsTheSameConfiguredWeights(t *testing.T) {
	router, cfg, traces := newConfiguredWeightRouter(t)
	upstream := cfg.GetConfig().Upstream[0]
	channels := []scheduler.ChannelInfo{{Index: 0, Name: upstream.Name, Status: upstream.Status}}
	filter, observe := router.CandidateFilterForWithActual(testProfile())
	if filter == nil || observe == nil {
		t.Fatal("configured routing did not return a filter and its trace observer")
	}
	if uid := observe(upstream.ChannelUID); uid != "" {
		t.Fatalf("observer reported trace %q before routing ran", uid)
	}
	result, err := filter(channels, func(scheduler.ChannelInfo) *config.UpstreamConfig { return &upstream },
		func(_ scheduler.ChannelInfo, cfg *config.UpstreamConfig) bool {
			return cfg.ChannelUID == upstream.ChannelUID
		})
	if err != nil || len(result) != 1 || result[0].Index != 0 {
		t.Fatalf("filter returned %+v, %v", result, err)
	}
	uid := observe(upstream.ChannelUID)
	records := traces.ListRecent(1)
	if uid == "" || len(records) != 1 || records[0].ActualChannelUID != upstream.ChannelUID || len(records[0].Candidates) == 0 {
		t.Fatalf("expected current trace for %q, observer returned %q and traces %+v", upstream.ChannelUID, uid, records)
	}
	for _, candidate := range records[0].Candidates {
		assertConfiguredRoutingWeightScores(t, candidate)
	}
}

func TestRouterWithoutARequestReturnsNoFilterOrObserver(t *testing.T) {
	router := &SmartRouter{}
	if filter, observe := router.CandidateFilterForWithActual(nil); filter != nil || observe != nil {
		t.Fatal("missing request produced a filter or an observer")
	}
	if plan := router.BuildPlan(nil); plan.Mode != RoutingModeDryRun || len(plan.Candidates) != 0 {
		t.Fatalf("missing request produced a nonempty preview: %+v", plan)
	}
}

func configuredRoutingWeights() map[string]float64 {
	return map[string]float64{
		"quality": 0.1, "stability": 0.2, "speed": 0.3, "cost": 0.4, "savings": 0.5,
		"tier_match": 0.6, "family": 0.7, "provider_quality": 0.8, "domain": 0.9,
	}
}

func newConfiguredWeightRouter(t *testing.T) (*SmartRouter, *config.ConfigManager, *TraceStore) {
	t.Helper()
	cfg := baseTestConfig()
	cfg.Upstream = cfg.Upstream[:1]
	cfg.AutopilotRouting.WeightOverrides = map[string]float64{
		"wQuality": 0.1, "wStability": 0.2, "wSpeed": 0.3, "wCost": 0.4, "wSavings": 0.5,
		"wTierMatch": 0.6, "wFamily": 0.7, "wProviderQuality": 0.8, "wDomain": 0.9,
	}
	manager, cleanup := createTestConfigManager(t, cfg)
	t.Cleanup(cleanup)
	traces := createTestTraceStore(t)
	return NewSmartRouter(nil, nil, traces, manager), manager, traces
}

func assertConfiguredRoutingWeightScores(t *testing.T, candidate RoutingCandidate) {
	t.Helper()
	actual := make(map[string]float64)
	for _, score := range candidate.Scores {
		if score.Dimension != "quota_headroom" {
			actual[score.Dimension] = score.Weight
		}
	}
	if want := configuredRoutingWeights(); !maps.Equal(actual, want) {
		t.Errorf("trace configured weights for %q = %v; want %v", candidate.ChannelUID, actual, want)
	}
}
