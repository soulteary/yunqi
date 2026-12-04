package autopilot

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/eventbus"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func openStateHistoryDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "state-history.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

func TestStateHistoryPreservesNewestFirstAfterRestart(t *testing.T) {
	db := openStateHistoryDB(t)
	store, err := NewStateEventStoreWithDB(db)
	require.NoError(t, err)
	now := time.Now().UTC().Truncate(time.Second)
	events := []eventbus.Event{
		{UID: "first", Type: eventbus.TypeKeyBlacklisted, Scope: eventbus.ScopeConfig, Subject: "channel-a", CreatedAt: now.Add(-2 * time.Minute)},
		{UID: "second", Type: eventbus.TypeKeyRestored, Scope: eventbus.ScopeConfig, Subject: "channel-b", CreatedAt: now.Add(-time.Minute)},
		{UID: "third", Type: eventbus.TypeCircuitBreakerStateChanged, Scope: eventbus.ScopeMetrics, Subject: "channel-a",
			ChannelKind: "responses", From: "open", To: "closed", Cause: "probe recovered", CreatedAt: now},
	}
	for _, event := range events {
		store.Record(event)
	}

	reopened, err := NewStateEventStoreWithDB(db)
	require.NoError(t, err)
	for _, current := range []*StateEventStore{store, reopened} {
		require.Equal(t, []*eventbus.Event{&events[2], &events[1], &events[0]}, current.ListRecent(10))
		require.Equal(t, []*eventbus.Event{&events[2], &events[0]}, current.ListBySubject("channel-a", 10))
		require.Equal(t, []*eventbus.Event{&events[2]}, current.ListRecent(1))
		require.Empty(t, current.ListBySubject("", 1))
		require.Empty(t, current.ListRecent(0))
	}
}

func TestStateHistoryHTTPFiltersEventsAndLimitsResults(t *testing.T) {
	store, err := NewStateEventStoreWithDB(nil)
	require.NoError(t, err)
	for i := range stateEventMaxRecords + 1 {
		subject := "first-channel"
		if i%2 != 0 {
			subject = "second-channel"
		}
		store.Record(eventbus.Event{
			UID: fmt.Sprintf("event-%d", i), Type: eventbus.TypeKeyRestored,
			Scope: eventbus.ScopeConfig, Subject: subject, CreatedAt: time.Now().UTC(),
		})
	}
	require.Len(t, store.ListRecent(stateEventMaxRecords+1), stateEventMaxRecords)
	require.Equal(t, "event-1", store.ListRecent(stateEventMaxRecords)[stateEventMaxRecords-1].UID)
	autoIDStore, err := NewStateEventStoreWithDB(nil)
	require.NoError(t, err)
	autoIDStore.Record(eventbus.Event{Type: eventbus.TypeKeyRestored, Subject: "first-channel"})
	require.NotEmpty(t, autoIDStore.ListRecent(1)[0].UID)
	require.False(t, autoIDStore.ListRecent(1)[0].CreatedAt.IsZero())

	app := httpbridge.NewApp()
	app.Get("/events", handleStateEvents(&Manager{stateEventStore: store}))
	app.Get("/empty", handleStateEvents(&Manager{}))
	router := httpbridge.Handler(app)
	for _, tt := range []struct {
		path  string
		want  int
		first string
	}{
		{"/events?limit=999", 200, "event-500"},
		{"/events?limit=bad", 50, "event-500"},
		{"/events?limit=1&subject=second-channel", 1, "event-499"},
		{"/events?subject=missing", 0, ""},
		{"/empty", 0, ""},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tt.path, nil))
		require.Equal(t, http.StatusOK, w.Code)
		var response StateEventsResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		require.Equal(t, tt.want, response.Total)
		require.Len(t, response.Events, tt.want)
		if tt.first != "" {
			require.Equal(t, tt.first, response.Events[0].UID)
		}
	}
}

func TestAdvisorDecisionHistoryReopensWithStatsAndRedactedList(t *testing.T) {
	db := openStateHistoryDB(t)
	store, err := NewAdvisorDecisionStoreWithDB(db)
	require.NoError(t, err)
	require.Zero(t, store.GetStats())
	now := time.Now().UTC().Truncate(time.Second)
	outcomes := []struct{ result, severity string }{
		{"matched", "none"}, {"fallback", "critical"}, {"user_override", "major"}, {"upstream_error", "minor"}, {"timeout", "none"},
	}
	for i, entry := range outcomes {
		decision := &AdvisorDecisionRecord{
			AdvisorUID: "advisor-fixture", AdvisorOriginTier: "local", RequestUID: "expected-request",
			TaskClass: TaskClassWorker, Mode: AdvisorStateShadow, Outcome: entry.result,
			MisrouteSeverity: entry.severity, PromptHash: "synthetic-hash", InputTokenBucket: "<1k",
			DefaultPlanHash: "fixture-plan", Applied: i == 0, LatencyMs: int64(10 + i),
			Hint:      TrustedRoutingHint{TaskClass: TaskClassWorker, ComplexityTier: "routine", Confidence: 0.9},
			CreatedAt: now.Add(time.Duration(i) * time.Second),
		}
		require.NoError(t, store.Record(decision))
		require.NotEmpty(t, decision.DecisionUID)
	}
	first := store.ListRecent(0)
	require.Len(t, first, 5)
	require.Empty(t, first[0].PromptHash)
	first[0].Outcome = "caller modification"
	require.Equal(t, "timeout", store.ListRecent(1)[0].Outcome)

	reopened, err := NewAdvisorDecisionStoreWithDB(db)
	require.NoError(t, err)
	stats := reopened.GetStats()
	require.Equal(t, 5, stats.TotalSamples)
	require.Equal(t, 1, stats.MatchedCount)
	require.Equal(t, 1, stats.FallbackCount)
	require.Equal(t, 1, stats.UserOverrideCount)
	require.Equal(t, 1, stats.UpstreamErrorCount)
	require.Equal(t, 1, stats.TimeoutCount)
	require.Equal(t, 2, stats.FalseDemotionCount)
	require.Equal(t, 1, stats.CriticalMisrouteCount)
	require.Equal(t, 12.0, stats.AvgLatencyMs)
	require.Equal(t, 0.2, stats.MatchRate)
	read := reopened.ListRecent(10)
	require.Equal(t, "timeout", read[0].Outcome)
	require.Equal(t, "expected-request", read[0].RequestUID)
	require.Empty(t, read[0].PromptHash)
	require.Equal(t, "routine", read[0].Hint.ComplexityTier)
	require.True(t, read[4].Applied)
}
