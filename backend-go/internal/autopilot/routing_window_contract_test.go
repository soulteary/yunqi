package autopilot

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRoutingWindowSeparatesAttemptsFromCompletedRequests(t *testing.T) {
	store := newRoutingReadinessTestStore(t)
	start := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	end := start.Add(routingWindowDuration)
	for _, tc := range []struct {
		uid       string
		mode      RoutingMode
		completed time.Time
		outcome   RoutingOutcome
		shadow    string
		actual    string
		match     bool
		failOpen  bool
	}{
		{"intermediate", RoutingModeAuto, start, RoutingOutcome{StatusCode: 503}, "expected", "other", false, false},
		{"cancelled", RoutingModeAuto, start.Add(time.Minute), RoutingOutcome{Terminal: true, Outcome: "cancelled"}, "", "other", false, false},
		{"completed", RoutingModeAuto, start.Add(2 * time.Minute), RoutingOutcome{Terminal: true, Success: true, StatusCode: 200, ChannelFallback: true, RequestDurationMs: 65000, FirstByteLatencyMs: 750}, "expected", "expected", true, true},
		{"failed", RoutingModeAuto, start.Add(3 * time.Minute), RoutingOutcome{Terminal: true, StatusCode: 502, RequestDurationMs: 950}, "", "other", false, false},
		{"other-mode", RoutingModeShadow, start.Add(4 * time.Minute), RoutingOutcome{Terminal: true, Success: true}, "", "other", false, false},
		{"previous-window", RoutingModeAuto, start.Add(-time.Second), RoutingOutcome{Terminal: true, Success: true}, "", "other", false, false},
		{"next-window", RoutingModeAuto, end, RoutingOutcome{Terminal: true, Success: true}, "", "other", false, false},
	} {
		store.Record(&RoutingDecisionTrace{
			TraceUID: tc.uid, Mode: tc.mode, RequestKind: "messages", TaskClass: TaskClassLightweight,
			CreatedAt: tc.completed.Add(-time.Second), ShadowChannelUID: tc.shadow,
			ActualChannelUID: tc.actual, Match: tc.match, FallbackUsed: tc.failOpen,
		})
		tc.outcome.CompletedAt = tc.completed
		require.NoError(t, store.RecordOutcome(tc.uid, tc.outcome), tc.uid)
	}

	summary, err := store.aggregateRoutingWindows(start, end, RoutingModeAuto)
	require.NoError(t, err)
	require.True(t, summary.FirstWindowAt.Equal(start), "first window = %s", summary.FirstWindowAt)
	require.True(t, summary.LastWindowAt.Equal(start), "last window = %s", summary.LastWindowAt)
	require.EqualValues(t, 4, summary.AttemptCount)
	require.EqualValues(t, 2, summary.RequestCount)
	require.EqualValues(t, 1, summary.SuccessCount)
	require.EqualValues(t, 1, summary.FailureCount)
	require.EqualValues(t, 1, summary.CancelledCount)
	require.EqualValues(t, 1, summary.AttemptFailureCount)
	require.EqualValues(t, 1, summary.ChannelFallbackCount)
	require.EqualValues(t, 1, summary.FailOpenCount)
	require.Equal(t, 0.5, summary.SuccessRate)
	require.Equal(t, 0.5, summary.FallbackRate)
	require.Equal(t, 0.5, summary.FailOpenRate)
	require.EqualValues(t, 2, summary.LatencySampleCount)
	require.EqualValues(t, 1, summary.FirstByteSampleCount)
	require.EqualValues(t, 120000, summary.P95LatencyMs)
	require.EqualValues(t, 1000, summary.P95FirstByteLatencyMs)

	comparison, err := store.AggregateComparisonStats(start, end, "")
	require.NoError(t, err)
	require.EqualValues(t, 2, comparison.ComparedCount)
	require.EqualValues(t, 1, comparison.MatchedCount)
	require.EqualValues(t, 1, comparison.MismatchCount)
	require.EqualValues(t, 3, comparison.UncomparedCount)

	empty, err := store.aggregateRoutingWindows(start, end, RoutingModeDryRun)
	require.NoError(t, err)
	require.Equal(t, RoutingWindowSummary{}, empty)
}
