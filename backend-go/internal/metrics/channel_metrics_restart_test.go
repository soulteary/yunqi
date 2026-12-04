package metrics

import (
	"path/filepath"
	"testing"
	"time"
)

func TestMetricsManagerRestoresRecentHistoryAndOlderTimestampsAfterRestart(t *testing.T) {
	config := &SQLiteStoreConfig{DBPath: filepath.Join(t.TempDir(), "metrics.db"), RetentionDays: 30}
	now := time.Now().UTC().Truncate(time.Second)
	recentSuccess := now.Add(-10 * time.Minute)
	recentFailure := now.Add(-8 * time.Minute)
	olderSuccess := now.Add(-48 * time.Hour)
	retryAt := now.Add(time.Hour)
	store := openMetricsRestartStore(t, config)
	const endpoint = "https://fixture.example.com"
	principalID := PrincipalAttributionID("principal:caller-fixture")
	if !ValidPrincipalAttributionID(principalID) {
		t.Fatal("fixture principal did not produce a valid attribution ID")
	}
	records := []PersistentRecord{
		{
			MetricsKey: "recent", BaseURL: endpoint, APIType: "messages", KeyMask: "fixture-recent",
			Timestamp: recentSuccess, Success: true, PrincipalID: principalID, CorrelationID: "request-fixture",
			Model: "fixture-model", InputTokens: 12, OutputTokens: 3, CacheReadTokens: 5,
		},
		{
			MetricsKey: "recent", BaseURL: endpoint, APIType: "messages", KeyMask: "fixture-recent",
			Timestamp: recentFailure, FailureClass: FailureClassClientCancel,
		},
		{
			MetricsKey: "older", BaseURL: endpoint, APIType: "messages", KeyMask: "fixture-older",
			Timestamp: olderSuccess, Success: true,
		},
		{
			MetricsKey: "other-protocol", BaseURL: endpoint, APIType: "responses", KeyMask: "fixture-other",
			Timestamp: recentSuccess, Success: true,
		},
	}
	for _, record := range records {
		store.AddRecord(record)
	}
	openedAt := now.Add(-20 * time.Minute)
	if err := store.UpsertCircuitState(PersistentCircuitState{
		MetricsKey: "circuit-only", BaseURL: endpoint, KeyMask: "fixture-circuit", APIType: "messages",
		CircuitState: CircuitStateOpen.String(), CircuitOpenedAt: &openedAt, NextRetryAt: &retryAt, BackoffLevel: 3,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openMetricsRestartStore(t, config)
	t.Cleanup(func() { _ = reopened.Close() })
	manager := NewMetricsManagerWithPersistence(20, 0.7, reopened, "messages")
	t.Cleanup(manager.Stop)

	snapshots := map[string]*KeyMetrics{}
	for _, metrics := range manager.GetAllKeyMetrics() {
		snapshots[metrics.MetricsKey] = metrics
	}
	if len(snapshots) != 3 || snapshots["other-protocol"] != nil {
		t.Fatalf("restored messages metrics contain unexpected keys: %v", snapshots)
	}
	checkMetricsRestoredRecentCounters(t, snapshots["recent"], recentSuccess, recentFailure)
	checkMetricsRestoredOlderAndCircuitOnly(t, snapshots["older"], snapshots["circuit-only"], olderSuccess, retryAt)
	checkMetricsRestoredRequestDetails(t, manager, principalID)
}

func openMetricsRestartStore(t *testing.T, config *SQLiteStoreConfig) *SQLiteStore {
	t.Helper()
	store, err := NewSQLiteStore(config)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func checkMetricsRestoredRecentCounters(t *testing.T, recent *KeyMetrics, success, failure time.Time) {
	t.Helper()
	if recent == nil {
		t.Fatal("recent metrics missing after restart")
	}
	if recent.RequestCount != 2 || recent.SuccessCount != 1 || recent.FailureCount != 1 || recent.ConsecutiveFailures != 0 {
		t.Errorf("restored recent counters = %+v", recent)
	}
	if recent.LastSuccessAt == nil || !recent.LastSuccessAt.Equal(success) ||
		recent.LastFailureAt == nil || !recent.LastFailureAt.Equal(failure) {
		t.Errorf("restored recent timestamps = %v/%v, want %v/%v", recent.LastSuccessAt, recent.LastFailureAt, success, failure)
	}
}

func checkMetricsRestoredOlderAndCircuitOnly(t *testing.T, older, circuit *KeyMetrics, olderSuccess, retryAt time.Time) {
	t.Helper()
	if older == nil || older.RequestCount != 0 || older.LastSuccessAt == nil || !older.LastSuccessAt.Equal(olderSuccess) {
		t.Errorf("historical key metadata = %+v, want timestamp only", older)
	}
	if circuit == nil || circuit.CircuitState != CircuitStateOpen || circuit.RequestCount != 0 ||
		circuit.NextRetryAt == nil || !circuit.NextRetryAt.Equal(retryAt) || circuit.BackoffLevel != 3 {
		t.Errorf("restored circuit-only metrics = %+v, want open until %v", circuit, retryAt)
	}
}

func checkMetricsRestoredRequestDetails(t *testing.T, manager *MetricsManager, principalID string) {
	t.Helper()
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	history := manager.keyMetrics["recent"].requestHistory
	if len(history) != 2 {
		t.Fatalf("restored history length = %d, want 2", len(history))
	}
	success, canceled := history[0], history[1]
	if !success.Success || success.PrincipalID != principalID || success.CorrelationID != "request-fixture" ||
		success.Model != "fixture-model" || success.InputTokens != 12 || success.OutputTokens != 3 || success.CacheReadInputTokens != 5 {
		t.Errorf("restored successful request = %+v", success)
	}
	if canceled.Success || canceled.FailureClass != FailureClassClientCancel {
		t.Errorf("restored canceled request = %+v", canceled)
	}
}

func TestMetricsCleanupClearsOnlyExpiredCircuitsInItsProtocol(t *testing.T) {
	config := &SQLiteStoreConfig{DBPath: filepath.Join(t.TempDir(), "metrics.db"), RetentionDays: 30}
	store := openMetricsRestartStore(t, config)
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now().UTC().Truncate(time.Second)
	const endpoint = "https://fixture.example.com"
	if err := store.batchInsertRecords([]PersistentRecord{
		{MetricsKey: "expired", BaseURL: endpoint, APIType: "messages", Timestamp: now.Add(-72 * time.Hour), Success: true},
		{MetricsKey: "active", BaseURL: endpoint, APIType: "messages", Timestamp: now.Add(-72 * time.Hour), Success: true},
		{MetricsKey: "active", BaseURL: endpoint, APIType: "messages", Timestamp: now.Add(-time.Hour), FailureClass: FailureClassRetryable},
	}); err != nil {
		t.Fatal(err)
	}
	retryAt := now.Add(time.Hour)
	for _, key := range []struct {
		name, apiType string
	}{
		{"expired", "messages"}, {"active", "messages"}, {"no-history", "messages"}, {"expired", "responses"},
	} {
		if err := store.UpsertCircuitState(PersistentCircuitState{
			MetricsKey: key.name, BaseURL: endpoint, KeyMask: "fixture-key", APIType: key.apiType,
			CircuitState: CircuitStateOpen.String(), NextRetryAt: &retryAt,
		}); err != nil {
			t.Fatal(err)
		}
	}
	manager := NewMetricsManagerWithPersistence(20, 0.7, store, "messages")
	t.Cleanup(manager.Stop)
	manager.cleanupStaleKeys()
	manager.cleanupStaleKeys()

	if active := manager.GetAllKeyMetrics(); len(active) != 1 || active[0].MetricsKey != "active" {
		t.Errorf("metrics after cleanup = %v, want the recently active key", active)
	}
	checkMetricsCleanupState(t, store, "messages", "active")
	checkMetricsCleanupState(t, store, "responses", "expired")
	records, err := store.LoadRecords(now.Add(-7*24*time.Hour), "messages")
	if err != nil || len(records) != 3 {
		t.Errorf("historical records after circuit cleanup = %d, err=%v, want all three records", len(records), err)
	}
}

func checkMetricsCleanupState(t *testing.T, store *SQLiteStore, apiType, key string) {
	t.Helper()
	states, err := store.LoadCircuitStates(apiType)
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 1 || states[key] == nil {
		t.Errorf("%s persisted circuits = %v, want only %s", apiType, states, key)
	}
}
