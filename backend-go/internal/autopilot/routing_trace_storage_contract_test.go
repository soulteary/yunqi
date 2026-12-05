package autopilot

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTraceSummarySkipsCorruptRowWithinMatchedReleaseAndCohort(t *testing.T) {
	db := newTestDB(t)
	store, err := NewTraceStoreWithDB(db)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	now := time.Now().UTC().Truncate(time.Second)
	insert := `INSERT INTO autopilot_routing_traces
	(trace_uid, schema_version, request_kind, task_class, mode, release_id, persistence_class, shadow_uid, actual_uid, match, created_at)
	VALUES (?, ?, 'chat', 'worker', 'shadow', ?, ?, 'shadow-channel', ?, ?, ?)`
	for _, row := range []struct {
		id, release, persistence, actual string
		version                          any
		match                            int
	}{
		{"row-mismatch", "target-release", "sampled", "actual-channel", 2, 0},
		{"row-malformed", "target-release", "sampled", "actual-channel", "invalid-version", 0},
		{"row-matching", "target-release", "sampled", "shadow-channel", 2, 1},
		{"row-other-release", "previous-release", "sampled", "actual-channel", 2, 0},
		{"row-other-cohort", "target-release", "terminal", "actual-channel", 2, 0},
	} {
		_, err := db.Exec(insert, row.id, row.version, row.release, row.persistence, row.actual, row.match, now.Format(time.RFC3339))
		require.NoError(t, err)
	}
	rows, partial, more, err := store.ListTraceSummary(10, true, "target-release", "sampled", "shadow")
	require.NoError(t, err)
	require.True(t, partial)
	require.False(t, more)
	require.Len(t, rows, 1)
	require.Equal(t, "row-mismatch", rows[0].TraceUID)
	require.Equal(t, "actual-channel", rows[0].ActualChannelUID)
	require.Equal(t, "target-release", rows[0].ReleaseID)
	require.Equal(t, now, rows[0].CreatedAt)
	_, err = store.GetTraceDetail("never-recorded")
	require.ErrorIs(t, err, sql.ErrNoRows)
}

func TestTraceStoreUpdatesPersistedMatchWithoutInsertingOtherDecisions(t *testing.T) {
	db := newTestDB(t)
	store, err := NewTraceStoreWithDB(db)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	now := time.Now().UTC().Truncate(time.Second)
	old := &RoutingDecisionTrace{TraceUID: "fixture-sampled", Mode: RoutingModeShadow, RequestedModel: "fixture-model", SelectedChannelUID: "recommended", ShadowChannelUID: "recommended", CreatedAt: now, ManualIntentUID: "fixture-intent"}
	store.Record(old)
	require.NoError(t, store.UpdateActualChannel("", "recommended"))
	require.NoError(t, store.UpdateActualChannel("unknown-trace", "recommended"))
	require.NoError(t, store.UpdateActualChannel(old.TraceUID, "recommended"))
	var persistedActual string
	var matched int
	require.NoError(t, db.QueryRow("SELECT actual_uid, match FROM autopilot_routing_traces WHERE trace_uid = ?", old.TraceUID).Scan(&persistedActual, &matched))
	require.Equal(t, "recommended", persistedActual)
	require.Equal(t, 1, matched)
	var count int
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM autopilot_routing_traces").Scan(&count))
	require.Equal(t, 1, count)
}

func TestTraceInflightCapacityRetainsNewestAndPromotesOnlyExistingTraces(t *testing.T) {
	store, err := NewTraceStoreWithDB(nil)
	require.NoError(t, err)
	base := time.Now().UTC().Add(-time.Hour)
	store.registerInflight(nil)
	store.registerInflight(&RoutingDecisionTrace{})
	old := &RoutingDecisionTrace{TraceUID: "oldest", CreatedAt: base}
	store.registerInflight(old)
	for i := 1; i <= 200; i++ {
		created := base.Add(time.Duration(i) * time.Second)
		store.registerInflight(&RoutingDecisionTrace{TraceUID: fmt.Sprintf("fixture-trace-%d", i), CreatedAt: created})
	}
	require.Equal(t, 200, store.inflightCount())
	require.Nil(t, store.promoteInflight(old.TraceUID))
	newest := "fixture-trace-200"
	promoted := store.promoteInflight(newest)
	require.NotNil(t, promoted)
	require.Equal(t, newest, promoted.TraceUID)
	require.Equal(t, 199, store.inflightCount())
	require.Nil(t, store.promoteInflight(newest))
}
