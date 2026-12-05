package metrics

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMetricsPrincipalMigrationRollsBackAndCanResumeAfterIndexConflict(t *testing.T) {
	db := recoveryBoundaryDB(t)
	execMetricFixtureSQL(t, db,
		"DROP INDEX idx_history_principal_id",
		"ALTER TABLE request_records DROP COLUMN principal_id",
		"CREATE TABLE idx_history_principal_id (marker TEXT)",
		"PRAGMA user_version = 11",
	)
	require.ErrorContains(t, initSchema(db), "idx_history_principal_id")
	assertMetricRecoveryVersion(t, db, 11)
	var count int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('request_records') WHERE name = 'principal_id'`).Scan(&count))
	require.Zero(t, count, "failed migration should roll back the newly added column")
	assertMetricRecoveryRecord(t, db)

	execMetricFixtureSQL(t, db, "DROP TABLE idx_history_principal_id")
	require.NoError(t, initSchema(db))
	assertMetricRecoveryVersion(t, db, 12)
	var principal string
	require.NoError(t, db.QueryRow(`SELECT principal_id FROM request_records WHERE metrics_key = 'fixture'`).Scan(&principal))
	require.Empty(t, principal)
	assertMetricRecoveryRecord(t, db)
}

func TestMetricsProxyMaskMigrationResumesAfterColumnWasAddedBeforeIndexConflict(t *testing.T) {
	db := recoveryBoundaryDB(t)
	execMetricFixtureSQL(t, db,
		"DROP INDEX idx_records_proxy_key_mask",
		"ALTER TABLE request_records DROP COLUMN proxy_key_mask",
		"CREATE TABLE idx_records_proxy_key_mask (marker TEXT)",
		"PRAGMA user_version = 3",
	)
	require.ErrorContains(t, initSchema(db), "migration v3->v4 failed")
	assertMetricRecoveryVersion(t, db, 3)
	var mask string
	require.NoError(t, db.QueryRow(`SELECT proxy_key_mask FROM request_records WHERE metrics_key = 'fixture'`).Scan(&mask))
	require.Empty(t, mask)
	assertMetricRecoveryRecord(t, db)

	execMetricFixtureSQL(t, db, "DROP TABLE idx_records_proxy_key_mask")
	require.NoError(t, initSchema(db))
	assertMetricRecoveryVersion(t, db, 12)
	assertMetricRecoveryRecord(t, db)
}

func recoveryBoundaryDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "metrics.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	require.NoError(t, initSchema(db))
	_, err = db.Exec(`INSERT INTO request_records (metrics_key, base_url, key_mask, timestamp, success, input_tokens) VALUES ('fixture', 'https://provider.example.test', 'fixture-mask', 1780000000, 1, 17)`)
	require.NoError(t, err)
	return db
}

func execMetricFixtureSQL(t *testing.T, db *sql.DB, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		_, err := db.Exec(statement)
		require.NoError(t, err)
	}
}

func assertMetricRecoveryVersion(t *testing.T, db *sql.DB, want int) {
	t.Helper()
	var got int
	require.NoError(t, db.QueryRow("PRAGMA user_version").Scan(&got))
	require.Equal(t, want, got)
}

func assertMetricRecoveryRecord(t *testing.T, db *sql.DB) {
	t.Helper()
	var input int
	require.NoError(t, db.QueryRow(`SELECT input_tokens FROM request_records WHERE metrics_key = 'fixture'`).Scan(&input))
	require.Equal(t, 17, input)
}
