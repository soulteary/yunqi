package metrics

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestSQLiteMetricsStartupResumesPartiallyAppliedSchemaUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.db")
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	// The older process installed these two columns before its version markers were saved.
	_, err = db.Exec(`
		CREATE TABLE request_records (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			metrics_key TEXT NOT NULL, base_url TEXT NOT NULL, key_mask TEXT NOT NULL,
			timestamp INTEGER NOT NULL, success INTEGER NOT NULL,
			failure_class TEXT NOT NULL DEFAULT '', input_tokens INTEGER DEFAULT 0,
			output_tokens INTEGER DEFAULT 0, cache_creation_tokens INTEGER DEFAULT 0,
			cache_read_tokens INTEGER DEFAULT 0, api_type TEXT NOT NULL DEFAULT 'messages',
			model TEXT DEFAULT '', proxy_key_mask TEXT NOT NULL DEFAULT '', channel_uid TEXT NOT NULL DEFAULT ''
		);
		PRAGMA user_version = 3;
	`)
	require.NoError(t, err)
	now := time.Now().UTC().Truncate(time.Second)
	_, err = db.Exec(`INSERT INTO request_records (
		metrics_key, base_url, key_mask, timestamp, success, input_tokens, output_tokens, model, proxy_key_mask, channel_uid
	) VALUES ('legacy','https://fixture.invalid','upstream-mask',?,1,11,5,'fixture-model','caller-mask','channel-preexisting')`, now.Unix())
	require.NoError(t, err)
	require.NoError(t, db.Close())

	cfg := SQLiteStoreConfig{DBPath: path, RetentionDays: 10_000}
	store, err := NewSQLiteStore(&cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	require.Equal(t, 366, store.retentionDays)
	version, err := store.schemaVersion()
	require.NoError(t, err)
	require.GreaterOrEqual(t, version, 12)
	records, err := store.LoadRecords(now.Add(-time.Minute), "messages")
	require.NoError(t, err)
	require.Len(t, records, 1)
	record := records[0]
	require.Equal(t, "channel-preexisting", record.ChannelUID)
	require.Equal(t, "caller-mask", record.ProxyKeyMask)
	require.Equal(t, "fixture-model", record.Model)
	require.EqualValues(t, 11, record.InputTokens)
	require.EqualValues(t, 5, record.OutputTokens)
	require.Empty(t, record.PrincipalID)
	require.False(t, record.EffectiveCostAvailable)

	require.NoError(t, store.Close())
	reopened, err := NewSQLiteStore(&cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reopened.Close()) })
	persisted, err := reopened.LoadRecords(now.Add(-time.Minute), "messages")
	require.NoError(t, err)
	require.Equal(t, records, persisted)
}

func TestSQLiteMetricsStartupLeavesInvalidDatabaseAndParentFileIntact(t *testing.T) {
	file := filepath.Join(t.TempDir(), "fixture.db")
	original := []byte("fixture file which is not a SQLite database")
	require.NoError(t, os.WriteFile(file, original, 0600))
	for _, path := range []string{file, filepath.Join(file, "metrics.db")} {
		store, err := NewSQLiteStore(&SQLiteStoreConfig{DBPath: path})
		if store != nil {
			_ = store.Close()
		}
		require.Error(t, err)
		require.Nil(t, store)
	}
	stored, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, original, stored)
}

func TestSQLiteMetricsIdentityMigrationRollsBackHistoryWhenCircuitWriteFails(t *testing.T) {
	for _, operation := range []string{"DELETE", "INSERT"} {
		t.Run(operation, func(t *testing.T) {
			store := newMetricsMigrationFixture(t)
			const baseURL, apiKey = "https://migration-metrics.invalid", "fixture-migration-key"
			legacy := GenerateMetricsKey(baseURL, apiKey)
			identity := GenerateMetricsIdentityKey(baseURL, apiKey, "claude")
			now := time.Now().UTC().Truncate(time.Second)
			_, err := store.db.Exec(`INSERT INTO request_records (metrics_key, base_url, key_mask, timestamp, success) VALUES (?, ?, 'mask', ?, 1)`, legacy, baseURL, now.Unix())
			require.NoError(t, err)
			require.NoError(t, store.UpsertCircuitState(PersistentCircuitState{
				MetricsKey: legacy, APIType: "messages", BaseURL: baseURL, KeyMask: "mask", CircuitState: "open", BackoffLevel: 3,
			}))
			_, err = store.db.Exec(`CREATE TRIGGER reject_fixture_circuit BEFORE ` + operation + ` ON circuit_states
				BEGIN SELECT RAISE(ABORT, 'fixture circuit storage unavailable'); END`)
			require.NoError(t, err)
			cfg := config.Config{Upstream: []config.UpstreamConfig{{BaseURL: baseURL, APIKeys: []string{apiKey}}}}
			require.ErrorContains(t, store.MigrateMetricsKeysToIdentity(cfg), "fixture circuit storage unavailable")
			assertMigratedMetricsIdentity(t, store, now, legacy, 2)

			_, err = store.db.Exec(`DROP TRIGGER reject_fixture_circuit`)
			require.NoError(t, err)
			require.NoError(t, store.MigrateMetricsKeysToIdentity(cfg))
			assertMigratedMetricsIdentity(t, store, now, identity, 3)
		})
	}
}

func newMetricsMigrationFixture(t *testing.T) *SQLiteStore {
	t.Helper()
	store, err := NewSQLiteStore(&SQLiteStoreConfig{DBPath: filepath.Join(t.TempDir(), "metrics.db"), RetentionDays: 30})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	_, err = store.db.Exec("PRAGMA user_version = 2")
	require.NoError(t, err)
	return store
}

func assertMigratedMetricsIdentity(t *testing.T, store *SQLiteStore, at time.Time, key string, version int) {
	t.Helper()
	records, err := store.LoadRecords(at.Add(-time.Minute), "messages")
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, key, records[0].MetricsKey)
	states, err := store.LoadCircuitStates("messages")
	require.NoError(t, err)
	require.Len(t, states, 1)
	state := states[key]
	require.NotNil(t, state)
	require.Equal(t, "open", state.CircuitState)
	require.Equal(t, 3, state.BackoffLevel)
	actual, err := store.schemaVersion()
	require.NoError(t, err)
	require.Equal(t, version, actual)
}

func TestSQLiteMetricsIdentityMergeKeepsMostSevereStateAndNewestRetrySchedule(t *testing.T) {
	store := newMetricsMigrationFixture(t)
	const baseURL, apiKey = "https://breaker-merge.invalid", "fixture-circuit-merge-key"
	legacy := GenerateMetricsKey(baseURL, apiKey)
	identity := GenerateMetricsIdentityKey(baseURL, apiKey, "claude")
	now := time.Now().UTC().Truncate(time.Second)
	for _, tt := range []struct {
		key, apiType, state             string
		openedAt, halfOpenedAt, retryAt time.Time
		backoff, successes, failures    int
		updatedAt                       time.Time
	}{
		{identity, "messages", "closed", now.Add(-time.Hour), now.Add(-time.Minute), now.Add(time.Minute), 1, 4, 1, now.Add(-time.Minute)},
		{legacy, "messages", "open", now, now.Add(time.Second), now.Add(3 * time.Minute), 3, 1, 8, now},
		{legacy, "chat", "half_open", now, now, now.Add(time.Minute), 1, 2, 1, now},
	} {
		_, err := store.db.Exec(`INSERT INTO circuit_states (
			metrics_key, api_type, base_url, key_mask, circuit_state, circuit_opened_at, half_open_at, next_retry_at,
			backoff_level, half_open_successes, consecutive_failures, updated_at
		) VALUES (?, ?, ?, 'mask', ?, ?, ?, ?, ?, ?, ?, ?)`, tt.key, tt.apiType, baseURL, tt.state,
			tt.openedAt.Unix(), tt.halfOpenedAt.Unix(), tt.retryAt.Unix(), tt.backoff, tt.successes, tt.failures, tt.updatedAt.Unix())
		require.NoError(t, err)
	}
	cfg := config.Config{Upstream: []config.UpstreamConfig{{BaseURL: baseURL, APIKeys: []string{apiKey}}}}
	require.NoError(t, store.MigrateMetricsKeysToIdentity(cfg))
	states, err := store.LoadCircuitStates("messages")
	require.NoError(t, err)
	require.Len(t, states, 1)
	merged := states[identity]
	require.NotNil(t, merged)
	require.Equal(t, "open", merged.CircuitState)
	require.Equal(t, 3, merged.BackoffLevel)
	require.Equal(t, 4, merged.HalfOpenSuccesses)
	require.EqualValues(t, 8, merged.ConsecutiveFailures)
	require.NotNil(t, merged.CircuitOpenedAt)
	require.NotNil(t, merged.HalfOpenAt)
	require.NotNil(t, merged.NextRetryAt)
	require.WithinDuration(t, now, *merged.CircuitOpenedAt, 0)
	require.WithinDuration(t, now.Add(time.Second), *merged.HalfOpenAt, 0)
	require.WithinDuration(t, now.Add(3*time.Minute), *merged.NextRetryAt, 0)
	chat, err := store.LoadCircuitStates("chat")
	require.NoError(t, err)
	require.Len(t, chat, 1)
	require.NotNil(t, chat[legacy])
	require.Equal(t, "half_open", chat[legacy].CircuitState)
}
