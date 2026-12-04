package metrics

import (
	"path/filepath"
	"testing"
	"time"
)

func TestMultiURLMetricsReportCombinesCircuitMetadataWithoutDuplicatingHistory(t *testing.T) {
	store, err := NewSQLiteStore(&SQLiteStoreConfig{DBPath: filepath.Join(t.TempDir(), "metrics.db"), RetentionDays: 30})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now().UTC().Truncate(time.Second)
	const primary = "https://primary.example.com"
	const backup = "https://backup.example.com"
	const active = "fixture-active"
	const archived = "fixture-archived"
	primaryID := GenerateMetricsIdentityKey(primary, active, "claude")
	backupID := GenerateMetricsIdentityKey(backup, active, "claude")
	archivedID := GenerateMetricsIdentityKey(primary, archived, "claude")
	archivedFailure := now.Add(-time.Minute)
	if err := store.batchInsertRecords([]PersistentRecord{
		{
			MetricsKey: primaryID, BaseURL: primary, APIType: "messages", KeyMask: "fixture-active-mask",
			Timestamp: now.Add(-5 * time.Minute), FailureClass: FailureClassRetryable,
		},
		{
			MetricsKey: backupID, BaseURL: backup, APIType: "messages", KeyMask: "fixture-active-mask",
			Timestamp: now.Add(-4 * time.Minute), Success: true,
		},
		{
			MetricsKey: archivedID, BaseURL: primary, APIType: "messages", KeyMask: "fixture-archive-mask",
			Timestamp: archivedFailure, FailureClass: FailureClassNonRetryable,
		},
	}); err != nil {
		t.Fatal(err)
	}
	firstOpened := now.Add(-5 * time.Minute)
	lastOpened := now.Add(-2 * time.Minute)
	firstRetry := now.Add(30 * time.Minute)
	lastRetry := now.Add(time.Hour)
	for _, circuit := range []PersistentCircuitState{
		{
			MetricsKey: primaryID, BaseURL: primary, APIType: "messages", KeyMask: "fixture-active-mask",
			CircuitState: CircuitStateOpen.String(), CircuitOpenedAt: &firstOpened, NextRetryAt: &firstRetry,
			ConsecutiveFailures: 1,
		},
		{
			MetricsKey: backupID, BaseURL: backup, APIType: "messages", KeyMask: "fixture-active-mask",
			CircuitState: CircuitStateHalfOpen.String(), CircuitOpenedAt: &lastOpened, NextRetryAt: &lastRetry,
			HalfOpenAt: &lastOpened, HalfOpenSuccesses: 1,
		},
	} {
		if err := store.UpsertCircuitState(circuit); err != nil {
			t.Fatal(err)
		}
	}
	manager := NewMetricsManagerWithPersistence(20, 0.7, store, "messages")
	t.Cleanup(manager.Stop)
	report := manager.ToResponseMultiURL(3, []string{primary, primary + "/v1", backup}, []string{active}, "claude", 25,
		[]string{archived, archived})
	assertCombinedMetricsCounters(t, report)
	assertCombinedMetricTime(t, "archived failure", report.LastFailureAt, archivedFailure)
	assertCombinedMetricTime(t, "last open", report.CircuitBrokenAt, lastOpened)
	assertCombinedMetricTime(t, "channel retry", report.NextRetryAt, lastRetry)
	if len(report.KeyMetrics) != 1 {
		t.Fatalf("report has %d individual keys, want just the active key", len(report.KeyMetrics))
	}
	key := report.KeyMetrics[0]
	if key.RequestCount != 2 || key.HalfOpenSuccesses != 1 || !key.CircuitBroken || key.KeyMask != "fixture-active-mask" {
		t.Errorf("combined metrics for active key = %+v", key)
	}
	assertCombinedMetricTime(t, "key retry", key.NextRetryAt, lastRetry)
}

func TestMultiURLMetricsReportDefaultsToNeutralRatesWithoutConfiguredEndpoints(t *testing.T) {
	manager := NewMetricsManager()
	t.Cleanup(manager.Stop)
	for _, urls := range [][]string{nil, {"https://fixture.example.com"}} {
		report := manager.ToResponseMultiURL(5, urls, nil, "claude", 10)
		if report.ChannelIndex != 5 || report.Latency != 10 || report.RequestCount != 0 ||
			report.SuccessRate != 100 || report.ErrorRate != 0 || len(report.KeyMetrics) != 0 {
			t.Errorf("metrics for unconfigured endpoints %v = %+v", urls, report)
		}
	}
}

func assertCombinedMetricsCounters(t *testing.T, report *MetricsResponse) {
	t.Helper()
	if report.ChannelIndex != 3 || report.Latency != 25 || report.RequestCount != 3 ||
		report.SuccessCount != 1 || report.FailureCount != 2 {
		t.Errorf("combined endpoint counters = %+v", report)
	}
	if report.CircuitState != CircuitStateHalfOpen.String() || report.HalfOpenSuccesses != 1 {
		t.Errorf("combined channel circuit state = %s, successes=%d", report.CircuitState, report.HalfOpenSuccesses)
	}
}

func assertCombinedMetricTime(t *testing.T, field string, timestamp *string, want time.Time) {
	t.Helper()
	if timestamp == nil {
		t.Fatalf("%s has no timestamp", field)
	}
	parsed, err := time.Parse(time.RFC3339, *timestamp)
	if err != nil || !parsed.Equal(want) {
		t.Errorf("%s timestamp = %q, err=%v, want %v", field, *timestamp, err, want)
	}
}
