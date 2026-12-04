package thinkingcache

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestFailedSameDatabaseReconfigurePreservesCacheLifetime(t *testing.T) {
	path := setupReconfigureFixture(t)
	require.NoError(t, addCleanupFailure(globalStore.db))

	err := Configure(Config{DBPath: path, TTL: time.Hour})
	require.ErrorContains(t, err, "fixture cleanup rejected")
	assertReconfigureFixtureReadable(t)
}

func TestFailedNewDatabaseReconfigurePreservesCacheLifetime(t *testing.T) {
	for _, tc := range []struct {
		name, wantError string
		invalidRecord   any
		rejectCleanup   bool
	}{
		{"cleanup failure", "fixture cleanup rejected", int64(0), true},
		{"scan failure", "invalid timestamp", "invalid timestamp", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupReconfigureFixture(t)
			path := filepath.Join(t.TempDir(), "candidate.sqlite")
			db, err := openSQLite(path)
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			require.NoError(t, initSQLiteSchema(db))
			_, err = db.Exec(`INSERT INTO claude_thinking_cache
				(cache_key, session_hash, fingerprint, thinking, expires_at, updated_at)
				VALUES ('invalid', 'fixture', 'reasoning', '', 0, ?)`, tc.invalidRecord)
			require.NoError(t, err)
			if tc.rejectCleanup {
				require.NoError(t, addCleanupFailure(db))
			}
			require.NoError(t, db.Close())

			err = Configure(Config{DBPath: path, TTL: time.Hour})
			require.ErrorContains(t, err, tc.wantError)
			assertReconfigureFixtureReadable(t)
		})
	}
}

func setupReconfigureFixture(t *testing.T) string {
	t.Helper()
	ResetForTest()
	t.Cleanup(ResetForTest)
	path := filepath.Join(t.TempDir(), "current.sqlite")
	require.NoError(t, Configure(Config{DBPath: path, TTL: 4 * time.Hour}))
	require.True(t, StoreResponsesReasoning("fixture-session", "fixture-item", "encrypted fixture"))
	key := cacheKey("fixture-session", responsesReasoningFingerprintPrefix+"fixture-item")
	updated := time.Now().Add(-2 * time.Hour)
	globalStore.mu.Lock()
	entry := globalStore.entries[key]
	entry.UpdatedAt = updated
	globalStore.entries[key] = entry
	globalStore.mu.Unlock()
	_, err := globalStore.db.Exec("UPDATE claude_thinking_cache SET updated_at = ? WHERE cache_key = ?", updated.Unix(), key)
	require.NoError(t, err)
	return path
}

func assertReconfigureFixtureReadable(t *testing.T) {
	t.Helper()
	value, ok := LookupResponsesReasoning("fixture-session", "fixture-item")
	require.True(t, ok, "a failed configuration must retain the prior cache lifetime")
	require.Equal(t, "encrypted fixture", value)
}

func addCleanupFailure(db *sql.DB) error {
	_, err := db.Exec(`CREATE TRIGGER reject_expired_fixture BEFORE DELETE ON claude_thinking_cache
		BEGIN SELECT RAISE(ABORT, 'fixture cleanup rejected'); END`)
	return err
}
