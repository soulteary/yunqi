package metrics

import (
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/types"
)

func TestIgnoredRequestLeavesTheNextPendingRequestAndPersistedUsageIntact(t *testing.T) {
	store, err := NewSQLiteStore(&SQLiteStoreConfig{DBPath: filepath.Join(t.TempDir(), "metrics.db"), RetentionDays: 7})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	manager := NewMetricsManagerWithPersistence(20, 0.7, store, "messages")
	t.Cleanup(manager.Stop)
	const baseURL = "https://fixture.example.com"
	const apiKey = "fixture-key"
	const serviceType = "claude"

	manager.RecordRequestEnd(baseURL, apiKey, serviceType)
	manager.RecordRequestFinalizeIgnored(baseURL, apiKey, serviceType, 0)
	if keys := manager.GetAllKeyMetrics(); len(keys) != 0 {
		t.Fatalf("ending an unknown request created %d metrics entries", len(keys))
	}
	manager.RecordRequestStart(baseURL, apiKey, serviceType)
	ignored := manager.RecordRequestConnected(baseURL, apiKey, serviceType, "discarded-attempt")
	manager.RecordRequestCorrelationID(baseURL, apiKey, serviceType, ignored, "discarded-correlation")
	manager.RecordRequestStart(baseURL, apiKey, serviceType)
	kept := manager.RecordRequestConnected(baseURL, apiKey, serviceType, "accepted-attempt")

	versionedURL := baseURL + "/v1"
	manager.RecordRequestFinalizeIgnored(versionedURL, apiKey, serviceType, ignored)
	manager.RecordRequestFinalizeIgnored(versionedURL, apiKey, serviceType, ignored)
	manager.RecordRequestEnd(versionedURL, apiKey, serviceType)
	checkIgnoredRequestCounters(t, manager, 1, 0, 0)
	manager.RecordRequestCorrelationID(versionedURL, apiKey, serviceType, kept, "accepted-correlation")
	manager.RecordRequestFinalizeSuccess(versionedURL, apiKey, serviceType, kept, &types.Usage{InputTokens: 36, OutputTokens: 7})
	manager.RecordRequestEnd(versionedURL, apiKey, serviceType)
	manager.RecordRequestEnd(versionedURL, apiKey, serviceType)
	checkIgnoredRequestCounters(t, manager, 0, 1, 1)

	store.flush()
	records, err := store.LoadRecords(time.Now().Add(-time.Hour), "messages")
	if err != nil || len(records) != 1 {
		t.Fatalf("persisted request count=%d, err=%v, want the accepted request only", len(records), err)
	}
	record := records[0]
	if record.Model != "accepted-attempt" || record.CorrelationID != "accepted-correlation" ||
		!record.Success || record.InputTokens != 36 || record.OutputTokens != 7 {
		t.Errorf("persisted accepted request = %+v", record)
	}
}

func TestRequestHistoryPrunesExpiredPendingEntriesWithoutLosingTheNextRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := NewMetricsManager()
		defer manager.Stop()
		const baseURL = "https://fixture.example.com"
		const apiKey = "fixture-key"
		const serviceType = "claude"
		manager.RecordSuccess(baseURL, apiKey, serviceType, "initial-success")
		expired := manager.RecordRequestConnected(baseURL, apiKey, serviceType, "expired-attempt")
		time.Sleep(25 * time.Hour)

		current := manager.RecordRequestConnected(baseURL, apiKey, serviceType, "current-attempt")
		manager.RecordRequestCorrelationID(baseURL, apiKey, serviceType, current, "current-correlation")
		manager.RecordRequestFinalizeSuccess(baseURL, apiKey, serviceType, current, &types.Usage{InputTokens: 9})
		manager.RecordRequestFinalizeIgnored(baseURL, apiKey, serviceType, expired)

		manager.mu.RLock()
		defer manager.mu.RUnlock()
		key := manager.keyMetrics[GenerateMetricsIdentityKey(baseURL, apiKey, serviceType)]
		if key == nil || len(key.requestHistory) != 1 || len(key.pendingHistoryIdx) != 0 {
			t.Fatalf("history or pending indexes after pruning = %+v", key)
		}
		record := key.requestHistory[0]
		if record.Model != "current-attempt" || record.CorrelationID != "current-correlation" || record.InputTokens != 9 {
			t.Errorf("retained request = %+v", record)
		}
	})
}

func checkIgnoredRequestCounters(t *testing.T, manager *MetricsManager, active, total, successful int64) {
	t.Helper()
	keys := manager.GetAllKeyMetrics()
	if len(keys) != 1 {
		t.Fatalf("metrics key count=%d, want 1 unified key", len(keys))
	}
	snapshot := keys[0]
	if snapshot.ActiveRequests != active || snapshot.RequestCount != total || snapshot.SuccessCount != successful ||
		snapshot.FailureCount != 0 || snapshot.ConsecutiveFailures != 0 || snapshot.CircuitState != CircuitStateClosed {
		t.Errorf("metrics after internal retry = %+v, want active=%d total=%d succeeded=%d", snapshot, active, total, successful)
	}
}
