package autopilot

import (
	"database/sql"
	"strings"
	"testing"
)

func TestSchemaMigrationKeepsLegacyRoutingDataOnFailureAndRetry(t *testing.T) {
	db := newTestDB(t)
	execRoutingMigrationFixture(t, db, legacyRoutingSchemaMissingLatencyBucket)

	if err := ensureSchemaVersion(db); err == nil || !strings.Contains(err.Error(), "first_byte_b7") {
		t.Fatalf("migration error = %v, want the missing legacy latency bucket", err)
	}
	checkRoutingMigrationVersion(t, db, 5)
	if exists, err := tableExists(db, "autopilot_routing_windows_v6"); err != nil || exists {
		t.Errorf("temporary routing table remains after rollback: exists=%t, err=%v", exists, err)
	}
	if exists, err := columnExists(db, "autopilot_routing_traces", "schema_version"); err != nil || exists {
		t.Errorf("trace schema changed despite failed migration: exists=%t, err=%v", exists, err)
	}
	var requestCount int
	if err := db.QueryRow("SELECT request_count FROM autopilot_routing_windows").Scan(&requestCount); err != nil || requestCount != 9 {
		t.Fatalf("legacy request count after rollback = %d, err=%v, want 9", requestCount, err)
	}

	execRoutingMigrationFixture(t, db, "ALTER TABLE autopilot_routing_windows ADD COLUMN first_byte_b7 INTEGER NOT NULL DEFAULT 0")
	if err := ensureSchemaVersion(db); err != nil {
		t.Fatalf("retry migration after fixing the legacy table: %v", err)
	}
	checkRoutingMigrationVersion(t, db, autopilotSchemaVersion)
	checkMigratedRoutingWindow(t, db)
	if err := ensureSchemaVersion(db); err != nil {
		t.Fatalf("recheck the migrated schema: %v", err)
	}
	checkMigratedRoutingWindow(t, db)
}

func checkMigratedRoutingWindow(t *testing.T, db *sql.DB) {
	t.Helper()
	var releaseID, cohort string
	var requests, successes, latencyBucket, comparisons int
	err := db.QueryRow(`
SELECT release_id, cohort, request_count, success_count, latency_b3, compared_count
FROM autopilot_routing_windows WHERE window_start = '2026-01-18T12:00:00Z'
`).Scan(&releaseID, &cohort, &requests, &successes, &latencyBucket, &comparisons)
	if err != nil {
		t.Fatal(err)
	}
	if releaseID != "legacy" || cohort != "treatment" || requests != 9 ||
		successes != 7 || latencyBucket != 4 || comparisons != 0 {
		t.Errorf("migrated routing window = %q/%q requests=%d successes=%d latency=%d comparisons=%d",
			releaseID, cohort, requests, successes, latencyBucket, comparisons)
	}
}

func checkRoutingMigrationVersion(t *testing.T, db *sql.DB, want int) {
	t.Helper()
	var got int
	if err := db.QueryRow("PRAGMA user_version").Scan(&got); err != nil || got != want {
		t.Errorf("routing database format version = %d, err=%v, want %d", got, err, want)
	}
}

func execRoutingMigrationFixture(t *testing.T, db *sql.DB, statement string) {
	t.Helper()
	if _, err := db.Exec(statement); err != nil {
		t.Fatal(err)
	}
}

const legacyRoutingSchemaMissingLatencyBucket = `
PRAGMA user_version = 5;
CREATE TABLE autopilot_routing_traces (
    trace_uid TEXT PRIMARY KEY,
    mode TEXT NOT NULL DEFAULT 'shadow',
    created_at TEXT NOT NULL
);
CREATE TABLE autopilot_routing_windows (
    window_start TEXT NOT NULL,
    mode TEXT NOT NULL,
    request_kind TEXT NOT NULL,
    task_class TEXT NOT NULL,
    attempt_count INTEGER NOT NULL DEFAULT 0,
    request_count INTEGER NOT NULL DEFAULT 0,
    success_count INTEGER NOT NULL DEFAULT 0,
    failure_count INTEGER NOT NULL DEFAULT 0,
    cancelled_count INTEGER NOT NULL DEFAULT 0,
    attempt_failure_count INTEGER NOT NULL DEFAULT 0,
    channel_fallback_count INTEGER NOT NULL DEFAULT 0,
    failopen_count INTEGER NOT NULL DEFAULT 0,
    latency_samples INTEGER NOT NULL DEFAULT 0,
    latency_b0 INTEGER NOT NULL DEFAULT 0,
    latency_b1 INTEGER NOT NULL DEFAULT 0,
    latency_b2 INTEGER NOT NULL DEFAULT 0,
    latency_b3 INTEGER NOT NULL DEFAULT 0,
    latency_b4 INTEGER NOT NULL DEFAULT 0,
    latency_b5 INTEGER NOT NULL DEFAULT 0,
    latency_b6 INTEGER NOT NULL DEFAULT 0,
    latency_b7 INTEGER NOT NULL DEFAULT 0,
    first_byte_samples INTEGER NOT NULL DEFAULT 0,
    first_byte_b0 INTEGER NOT NULL DEFAULT 0,
    first_byte_b1 INTEGER NOT NULL DEFAULT 0,
    first_byte_b2 INTEGER NOT NULL DEFAULT 0,
    first_byte_b3 INTEGER NOT NULL DEFAULT 0,
    first_byte_b4 INTEGER NOT NULL DEFAULT 0,
    first_byte_b5 INTEGER NOT NULL DEFAULT 0,
    first_byte_b6 INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (window_start, mode, request_kind, task_class)
);
INSERT INTO autopilot_routing_windows (
    window_start, mode, request_kind, task_class, request_count, success_count, latency_b3
) VALUES ('2026-01-18T12:00:00Z', 'shadow', 'messages', 'worker', 9, 7, 4);
`
