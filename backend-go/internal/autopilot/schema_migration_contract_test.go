package autopilot

import (
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"testing"
)

func TestCurrentSchemaRepairsProfileAndTraceColumnsWithoutOverwritingData(t *testing.T) {
	db := newTestDB(t)
	execRoutingMigrationFixture(t, db, fmt.Sprintf("PRAGMA user_version = %d", autopilotSchemaVersion))
	execRoutingMigrationFixture(t, db, `
CREATE TABLE autopilot_endpoint_profiles (endpoint_uid TEXT PRIMARY KEY, account_uid TEXT NOT NULL DEFAULT '');
INSERT INTO autopilot_endpoint_profiles VALUES ('persisted-endpoint', 'existing-account');
CREATE TABLE autopilot_routing_traces (trace_uid TEXT PRIMARY KEY, outcome TEXT NOT NULL DEFAULT '');
INSERT INTO autopilot_routing_traces VALUES ('persisted-trace', 'success');`)
	for i := 0; i < 2; i++ {
		if err := ensureSchemaVersion(db); err != nil {
			t.Fatalf("repair current schema (pass %d): %v", i+1, err)
		}
		checkRoutingMigrationVersion(t, db, autopilotSchemaVersion)
		var accountUID, credentialUID string
		err := db.QueryRow(`SELECT account_uid, credential_uid FROM autopilot_endpoint_profiles WHERE endpoint_uid = 'persisted-endpoint'`).Scan(&accountUID, &credentialUID)
		if err != nil || accountUID != "existing-account" || credentialUID != "" {
			t.Fatalf("endpoint data after repair = %q / %q, error %v", accountUID, credentialUID, err)
		}
		var outcome, actualModel, actualEffort, releaseID, details string
		var schemaVersion int
		err = db.QueryRow(`SELECT outcome, actual_model, actual_effort, release_id, details_json, schema_version
FROM autopilot_routing_traces WHERE trace_uid = 'persisted-trace'`).Scan(&outcome, &actualModel, &actualEffort, &releaseID, &details, &schemaVersion)
		if err != nil || outcome != "success" || actualModel != "" || actualEffort != "" || releaseID != "legacy" || details != "{}" || schemaVersion != 1 {
			t.Fatalf("trace data after repair = %q / %q / %q / %q / %q / %d, error %v", outcome, actualModel, actualEffort, releaseID, details, schemaVersion, err)
		}
	}
}

func TestLegacyRoutingVersionCanResumeWithAlreadyMigratedWindows(t *testing.T) {
	db := newTestDB(t)
	if err := initRoutingSafetySchema(db); err != nil {
		t.Fatal(err)
	}
	execRoutingMigrationFixture(t, db, `
PRAGMA user_version = 5;
INSERT INTO autopilot_routing_windows (window_start, release_id, policy_fingerprint, cohort, mode, request_kind, task_class, request_count)
VALUES ('2026-08-18T12:00:00Z', 'release-kept', 'policy-kept', 'control', 'auto', 'messages', 'lightweight', 7);
INSERT INTO autopilot_auto_safety_events (event_uid, from_mode, to_mode, created_at)
VALUES ('event-kept', 'shadow', 'auto', '2026-08-18T12:00:00Z');`)
	if err := ensureSchemaVersion(db); err != nil {
		t.Fatalf("resume legacy migration: %v", err)
	}
	checkRoutingMigrationVersion(t, db, autopilotSchemaVersion)
	var requests int
	err := db.QueryRow(`SELECT request_count FROM autopilot_routing_windows
WHERE release_id = 'release-kept' AND policy_fingerprint = 'policy-kept' AND cohort = 'control'`).Scan(&requests)
	if err != nil || requests != 7 {
		t.Fatalf("existing release window requests = %d, error %v, want 7", requests, err)
	}
	var fromMode, toMode, releaseID, policy string
	err = db.QueryRow(`SELECT from_mode, to_mode, release_id, policy_fingerprint FROM autopilot_auto_safety_events
WHERE event_uid = 'event-kept'`).Scan(&fromMode, &toMode, &releaseID, &policy)
	if err != nil || fromMode != "shadow" || toMode != "auto" || releaseID != "" || policy != "" {
		t.Fatalf("preserved safety event = %q to %q / %q / %q, error %v", fromMode, toMode, releaseID, policy, err)
	}
	var indexName string
	err = db.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 'autopilot_discovery_tasks' AND name = 'idx_discovery_tasks_status'`).Scan(&indexName)
	if err != nil || indexName != "idx_discovery_tasks_status" {
		t.Fatalf("discovery migration index = %q, error %v", indexName, err)
	}
}

func TestReadOnlyAutopilotDatabasePreservesLegacyVersionForWritableRetry(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "autopilot.sqlite")
	writable, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writable.Close() })
	execRoutingMigrationFixture(t, writable, `
PRAGMA user_version = 7;
CREATE TABLE autopilot_routing_traces (trace_uid TEXT PRIMARY KEY);
INSERT INTO autopilot_routing_traces VALUES ('existing-trace');`)
	readOnlyURI := url.URL{Scheme: "file", Path: databasePath, RawQuery: "mode=ro"}
	readOnly, err := sql.Open("sqlite", readOnlyURI.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = readOnly.Close() }()
	if err := ensureSchemaVersion(readOnly); err == nil {
		t.Fatal("read-only database accepted a pending schema upgrade")
	}
	checkRoutingMigrationVersion(t, readOnly, 7)
	if exists, err := columnExists(readOnly, "autopilot_routing_traces", "actual_model"); err != nil || exists {
		t.Fatalf("read-only attempt changed the trace schema: column=%t, error=%v", exists, err)
	}

	if err := ensureSchemaVersion(writable); err != nil {
		t.Fatalf("retry on writable database: %v", err)
	}
	checkRoutingMigrationVersion(t, writable, autopilotSchemaVersion)
	var actualModel string
	if err := writable.QueryRow(`SELECT actual_model FROM autopilot_routing_traces WHERE trace_uid = 'existing-trace'`).Scan(&actualModel); err != nil || actualModel != "" {
		t.Fatalf("trace after writable retry = %q, error %v", actualModel, err)
	}
}
