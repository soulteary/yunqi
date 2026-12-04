package autopilot

import (
	"testing"
	"time"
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
		if err := store.RecordOutcome(tc.uid, tc.outcome); err != nil {
			t.Fatalf("RecordOutcome(%s): %v", tc.uid, err)
		}
	}

	summary, err := store.aggregateRoutingWindows(start, end, RoutingModeAuto)
	if err != nil {
		t.Fatal(err)
	}
	if !summary.FirstWindowAt.Equal(start) || !summary.LastWindowAt.Equal(start) {
		t.Errorf("aggregated windows start %s and %s; want only %s", summary.FirstWindowAt, summary.LastWindowAt, start)
	}
	if summary.AttemptCount != 4 || summary.RequestCount != 2 || summary.SuccessCount != 1 || summary.FailureCount != 1 ||
		summary.CancelledCount != 1 || summary.AttemptFailureCount != 1 {
		t.Errorf("unexpected attempt and completion counts: %+v", summary)
	}
	if summary.ChannelFallbackCount != 1 || summary.FailOpenCount != 1 || summary.SuccessRate != 0.5 ||
		summary.FallbackRate != 0.5 || summary.FailOpenRate != 0.5 {
		t.Errorf("unexpected completed-request rates: %+v", summary)
	}
	if summary.LatencySampleCount != 2 || summary.FirstByteSampleCount != 1 || summary.P95LatencyMs != 120000 || summary.P95FirstByteLatencyMs != 1000 {
		t.Errorf("unexpected latency sample counts and p95: %+v", summary)
	}

	comparison, err := store.AggregateComparisonStats(start, end, "")
	if err != nil {
		t.Fatal(err)
	}
	if comparison.ComparedCount != 2 || comparison.MatchedCount != 1 || comparison.MismatchCount != 1 || comparison.UncomparedCount != 3 {
		t.Errorf("unexpected comparison states across the window: %+v", comparison)
	}

	empty, err := store.aggregateRoutingWindows(start, end, RoutingModeDryRun)
	if err != nil || empty != (RoutingWindowSummary{}) {
		t.Fatalf("summary for unrecorded mode = (%+v, %v), want empty", empty, err)
	}
}
