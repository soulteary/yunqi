package metrics

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMetricsDeleteReportsCompletedBatchBeforeStorageFailure(t *testing.T) {
	store := metricsDeletionStore(t)
	keys := seedMetricsDeletionBatch(t, store, 501)
	last := keys[len(keys)-1]
	_, err := store.db.Exec(`CREATE TRIGGER reject_last_record BEFORE DELETE ON request_records
		WHEN OLD.metrics_key = 'fixture-500'
		BEGIN SELECT RAISE(ABORT, 'last batch unavailable'); END`)
	require.NoError(t, err)

	deleted, err := store.DeleteRecordsByMetricsKeys(keys, "messages")
	require.EqualValues(t, 500, deleted)
	require.ErrorContains(t, err, "batch 500-501 failed")
	require.ErrorContains(t, err, "last batch unavailable")
	rows, err := store.LoadRecords(time.Now().Add(-time.Minute), "messages")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, last, rows[0].MetricsKey)

	_, err = store.db.Exec("DROP TRIGGER reject_last_record")
	require.NoError(t, err)
	deleted, err = store.DeleteRecordsByMetricsKeys(keys, "messages")
	require.NoError(t, err)
	require.EqualValues(t, 1, deleted)
	rows, err = store.LoadRecords(time.Now().Add(-time.Minute), "messages")
	require.NoError(t, err)
	require.Empty(t, rows)
}

func TestMetricsDeleteCanRetryCircuitCleanupAfterRequestsWereRemoved(t *testing.T) {
	store := metricsDeletionStore(t)
	const url, key, service = "https://fixture.example.test", "fixture-key", "claude"
	manager := NewMetricsManagerWithPersistence(10, 0.5, store, "messages")
	t.Cleanup(manager.Stop)
	for i := 0; i < 5; i++ {
		manager.RecordFailure(url, key, service, "")
	}
	metrics := manager.GetKeyMetrics(url, key, service)
	require.NotNil(t, metrics)
	require.Equal(t, CircuitStateOpen, metrics.CircuitState)
	_, err := store.db.Exec(`CREATE TRIGGER reject_circuit_cleanup BEFORE DELETE ON circuit_states
		BEGIN SELECT RAISE(ABORT, 'circuit fixture unavailable'); END`)
	require.NoError(t, err)

	require.EqualValues(t, 5, manager.DeleteByMetricsKeys([]string{metrics.MetricsKey}))
	require.Nil(t, manager.GetKeyMetrics(url, key, service))
	states, err := store.LoadCircuitStates("messages")
	require.NoError(t, err)
	require.Contains(t, states, metrics.MetricsKey)
	_, err = store.db.Exec("DROP TRIGGER reject_circuit_cleanup")
	require.NoError(t, err)
	require.Zero(t, manager.DeleteByMetricsKeys([]string{metrics.MetricsKey}))
	states, err = store.LoadCircuitStates("messages")
	require.NoError(t, err)
	require.NotContains(t, states, metrics.MetricsKey)
}

func metricsDeletionStore(t *testing.T) *SQLiteStore {
	t.Helper()
	store, err := NewSQLiteStore(&SQLiteStoreConfig{DBPath: filepath.Join(t.TempDir(), "metrics.db"), RetentionDays: 7})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func seedMetricsDeletionBatch(t *testing.T, store *SQLiteStore, n int) []string {
	t.Helper()
	tx, err := store.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	const insert = `INSERT INTO request_records (metrics_key, base_url, key_mask, timestamp, success, api_type) VALUES (?, 'https://fixture.example.test', 'mask', ?, 1, 'messages')`
	keys := make([]string, n)
	stamp := time.Now().Unix()
	for i := range keys {
		keys[i] = fmt.Sprintf("fixture-%03d", i)
		_, err = tx.Exec(insert, keys[i], stamp)
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit())
	return keys
}
