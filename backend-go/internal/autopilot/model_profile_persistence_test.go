package autopilot

import (
	"math"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestModelProfileStoreReopensOwnDatabaseAndSkipsMalformedHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile-fixture.sqlite")
	store, err := NewModelProfileStore(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	working := ModelProfile{ChannelUID: "fixture-channel", ChannelID: 3, ChannelKind: "messages", ServiceType: "claude", MetricsKey: "fixture-key", ModelID: "working", ContextTokens: 48000}
	require.Error(t, store.Upsert(&ModelProfile{ModelID: "missing-channel"}))
	require.Error(t, store.Upsert(&ModelProfile{ChannelUID: working.ChannelUID}))
	require.NoError(t, store.Upsert(&working))
	corrupt := working
	corrupt.ModelID = "invalid-score"
	corrupt.ProviderQualityScore = math.NaN()
	require.NoError(t, store.Upsert(&corrupt))
	_, err = store.DB().Exec(`INSERT INTO autopilot_model_profiles VALUES
	('fixture-channel', 3, 'messages', 'claude', 'fixture-key', 'broken-history', '{', '2026-01-12T12:00:00Z')`)
	require.NoError(t, err)
	require.NoError(t, store.Close())
	require.Error(t, store.DB().Ping())

	reopened, err := NewModelProfileStore(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reopened.Close()) })
	profiles := reopened.ListByChannel(working.ChannelUID)
	require.Equal(t, []ModelProfile{working}, profiles)
	require.Nil(t, reopened.Get(working.ChannelUID, working.ChannelKind, working.MetricsKey, corrupt.ModelID))
	require.Nil(t, reopened.Get(working.ChannelUID, working.ChannelKind, working.MetricsKey, "broken-history"))
}

func TestModelProfileStoreReconciliationKeepsRediscoveredAndSiblingModels(t *testing.T) {
	db := newTestDB(t)
	store, err := NewModelProfileStoreWithDB(db)
	require.NoError(t, err)
	base := ModelProfile{ChannelUID: "fixture-channel", ChannelKind: "messages", ServiceType: "claude", MetricsKey: "active", ModelID: "kept"}
	removed, rediscovered, sibling := base, base, base
	removed.ModelID = "archived"
	rediscovered.ModelID = "returns"
	sibling.MetricsKey = "sibling"
	sibling.ModelID = removed.ModelID
	for _, profile := range []*ModelProfile{&base, &removed, &rediscovered, &sibling} {
		require.NoError(t, store.Upsert(profile))
	}
	require.NoError(t, store.Flush())
	keep := map[string]struct{}{base.ModelID: {}}
	require.Equal(t, []string{removed.ModelID, rediscovered.ModelID}, store.ReconcileModels(base.ChannelUID, base.ChannelKind, base.MetricsKey, keep))
	rediscovered.ContextTokens = 96000
	require.NoError(t, store.Upsert(&rediscovered))
	require.NoError(t, store.Close())
	require.NoError(t, db.Ping())

	reopened, err := NewModelProfileStoreWithDB(db)
	require.NoError(t, err)
	binding := modelProfileBindingKey(base.ChannelUID, base.ChannelKind, base.MetricsKey)
	reopened.ReplaceActiveBindings(map[string]struct{}{binding: {}, "": {}})
	require.ElementsMatch(t, []ModelProfile{base, rediscovered}, reopened.ListActiveByChannel(base.ChannelUID))
	require.Empty(t, reopened.GetModelProfiles(sibling.ChannelUID, sibling.ChannelKind, sibling.MetricsKey))
	require.Equal(t, &sibling, reopened.Get(sibling.ChannelUID, sibling.ChannelKind, sibling.MetricsKey, sibling.ModelID))
	require.Nil(t, reopened.Get(removed.ChannelUID, removed.ChannelKind, removed.MetricsKey, removed.ModelID))
}

func TestModelProfileStoreRejectsIncompatibleTableWithoutChangingData(t *testing.T) {
	db := newTestDB(t)
	_, err := db.Exec(`CREATE TABLE autopilot_model_profiles (legacy TEXT PRIMARY KEY);
	INSERT INTO autopilot_model_profiles VALUES ('historical-profile')`)
	require.NoError(t, err)
	store, err := NewModelProfileStoreWithDB(db)
	require.Error(t, err)
	require.Nil(t, store)
	var historical string
	require.NoError(t, db.QueryRow("SELECT legacy FROM autopilot_model_profiles").Scan(&historical))
	require.Equal(t, "historical-profile", historical)
}

func TestSchemaMigrationRollsBackTraceAndSafetyChangesWhenIndexFails(t *testing.T) {
	db := newTestDB(t)
	execRoutingMigrationFixture(t, db, `
	PRAGMA user_version = 5;
	CREATE TABLE autopilot_routing_traces (trace_uid TEXT PRIMARY KEY, created_at TEXT NOT NULL);
	CREATE TABLE autopilot_auto_safety_events (event_uid TEXT PRIMARY KEY);
	INSERT INTO autopilot_routing_traces VALUES ('legacy-trace', '2026-01-12T12:00:00Z');
	INSERT INTO autopilot_auto_safety_events VALUES ('legacy-event');`)
	require.ErrorContains(t, ensureSchemaVersion(db), "mode")
	checkRoutingMigrationVersion(t, db, 5)
	for _, table := range []string{"autopilot_routing_traces", "autopilot_auto_safety_events"} {
		got, err := columnExists(db, table, "release_id")
		require.NoError(t, err)
		require.False(t, got, table)
	}
	var event string
	require.NoError(t, db.QueryRow("SELECT event_uid FROM autopilot_auto_safety_events").Scan(&event))
	require.Equal(t, "legacy-event", event)

	execRoutingMigrationFixture(t, db, `ALTER TABLE autopilot_routing_traces ADD COLUMN mode TEXT NOT NULL DEFAULT 'shadow'`)
	require.NoError(t, ensureSchemaVersion(db))
	checkRoutingMigrationVersion(t, db, autopilotSchemaVersion)
	var trace, release, mode string
	require.NoError(t, db.QueryRow("SELECT trace_uid, release_id, mode FROM autopilot_routing_traces").Scan(&trace, &release, &mode))
	require.Equal(t, []string{"legacy-trace", "legacy", "shadow"}, []string{trace, release, mode})
}
