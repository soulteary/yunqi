package autopilot

import "testing"

func TestBenchmarkSelectionReportUsesProbedModelsAndEnforcesContextFloors(t *testing.T) {
	store, err := NewModelProfileStoreWithDB(newTestDB(t))
	if err != nil {
		t.Fatal(err)
	}
	resolver := NewModelResolver(store, nil)
	const poolUID = "benchmark-test-pool"
	unprobed := &ModelProfile{
		ChannelUID: poolUID, ChannelKind: "messages", MetricsKey: "test-binding",
		ModelID: "fixture-unprobed-model", QualityTier: QualityTierPremium, ContextTokens: 2_000_000,
	}
	if err := store.Upsert(unprobed); err != nil {
		t.Fatal(err)
	}
	if got := GenerateBenchmarkSelectionReport(resolver, poolUID); got != nil {
		t.Fatalf("report with only an unprobed model = %+v", got)
	}

	short := *unprobed
	short.ModelID, short.ContextTokens, short.ProbeSuccess = "fixture-short-context", 120_000, true
	long := *unprobed
	long.ModelID, long.ContextTokens, long.ProbeSuccess = "fixture-long-context", 400_000, true
	foreign := *unprobed
	foreign.ChannelUID, foreign.ModelID, foreign.ProbeSuccess = "different-pool", "fixture-other-pool", true
	for _, model := range []*ModelProfile{&short, &long, &foreign} {
		if err := store.Upsert(model); err != nil {
			t.Fatal(err)
		}
	}

	report := GenerateBenchmarkSelectionReport(resolver, poolUID)
	if report == nil || report.PoolSize != 2 || report.GeneratedAt.IsZero() {
		t.Fatalf("report = %+v, want two probed models from the selected pool", report)
	}
	assertBenchmarkReportContextRows(t, report, long.ModelID)
}

func assertBenchmarkReportContextRows(t *testing.T, report *BenchmarkModelSelectionReport, longModelID string) {
	t.Helper()
	rows := make(map[int]BenchmarkReportRow)
	for _, scenario := range report.Scenarios {
		if scenario.TaskClass == TaskClassLongContext {
			rows[scenario.MinContextTokens] = scenario.Row
		}
	}
	available := rows[200_000]
	if available.SelectedModel != longModelID || available.Anomaly != "" || available.BenchmarkKnown {
		t.Errorf("200K context report = %+v, want the eligible model without measured benchmark evidence", available)
	}
	if len(available.TopCandidates) != 1 || available.TopCandidates[0].Model != longModelID {
		t.Errorf("200K candidates = %+v, want only %q", available.TopCandidates, longModelID)
	}
	unavailable := rows[1_000_000]
	if unavailable.Anomaly != "no_eligible_after_floor" || unavailable.SelectedModel != "" || len(unavailable.TopCandidates) != 0 {
		t.Errorf("1M context report = %+v, want an empty result with the capability-floor anomaly", unavailable)
	}
}
