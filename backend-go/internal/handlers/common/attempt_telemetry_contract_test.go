package common

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChannelAttemptLogKeepsMetadataAcrossLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const key = "fixture-metrics"
		store := metrics.NewChannelLogStore()
		start := time.Now()
		id := CreatePendingLog(
			store, key, 4, "fixture channel", "model-upstream", "model-client", "medium", "high", "fixture-credential",
			"https://example.test", "Responses", "response.create", "", &types.AgentContext{ParentThreadID: "fixture-thread"}, "session",
			WithProxyKeyMask("proxy***key"), WithRequestCorrelationID("fixture-correlation"), WithAutopilotTraceUID("fixture-trace"),
			WithEffortDecisionSource("autopilot"), WithEffortClampedByClient(true), WithMappingFailReason("no_profile"), nil,
		)
		require.NotEmpty(t, id)
		time.Sleep(3 * time.Millisecond)
		UpdateLogStatus(store, key, id, metrics.StatusConnecting)
		time.Sleep(4 * time.Millisecond)
		UpdateLogStatus(store, key, id, metrics.StatusFirstByte)
		time.Sleep(5 * time.Millisecond)
		UpdateLogStatus(store, key, id, metrics.StatusStreaming)
		time.Sleep(9 * time.Millisecond)
		CompleteLog(store, key, id, 0, false, "client canceled", true)

		entries := store.Get(key)
		require.Len(t, entries, 1)
		entry := entries[0]
		require.NotNil(t, entry.ConnectedAt)
		require.NotNil(t, entry.FirstByteAt)
		assert.Equal(t, 3*time.Millisecond, entry.ConnectedAt.Sub(start))
		assert.Equal(t, 7*time.Millisecond, entry.FirstByteAt.Sub(start))
		assert.EqualValues(t, 21, entry.DurationMs)
		assert.Equal(t, metrics.StatusCancelled, entry.Status)
		assert.True(t, entry.IsRetry)
		assert.Equal(t, metrics.RequestSourceProxy, entry.RequestSource)
		assert.Equal(t, "fixture-thread", entry.ParentThreadID)
		assert.Equal(t, "fixture-correlation", entry.RequestCorrelationID)
		assert.Equal(t, "fixture-trace", entry.AutopilotTraceUID)
		assert.Equal(t, "proxy***key", entry.ProxyKeyMask)
		assert.NotEqual(t, "fixture-credential", entry.KeyMask)
		assert.Equal(t, "autopilot", entry.EffortDecisionSource)
		assert.True(t, entry.EffortClampedByClient)
		assert.Equal(t, "no_profile", entry.MappingFailReason)
	})
}

func TestUpstreamAttemptTelemetryRecordsFinalWireModel(t *testing.T) {
	original := attemptRecorderHook
	t.Cleanup(func() { SetAttemptRecorderHook(original) })

	var gotTrace string
	var got autopilot.EndpointAttemptSummary
	SetAttemptRecorderHook(func(trace string, attempt autopilot.EndpointAttemptSummary) {
		gotTrace, got = trace, attempt
	})
	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	httpbridge.SetValue(c, "ccx.autopilot_trace_uid", "fixture-trace")
	httpbridge.SetValue(c, autopilotActualModelKey, "model-upstream")
	httpbridge.SetValue(c, autopilotActualEffortKey, "high")
	httpbridge.SetValue(c, "ccx.autopilot_consumption_policy", "opportunistic")
	httpbridge.SetValue(c, "ccx.autopilot_configured_cost_multiplier", 0.5)
	recordAttemptCompleted(c, "fixture-attempt", "fixture-channel", "success", http.StatusAccepted, 17)
	assert.Equal(t, "fixture-trace", gotTrace)
	assert.Equal(t, "fixture-attempt", got.AttemptUID)
	assert.Equal(t, "completed", got.Status)
	assert.Equal(t, "model-upstream", got.ActualModel)
	assert.Equal(t, "high", got.ActualEffort)
	assert.Equal(t, "opportunistic", got.ConsumptionPolicy)
	assert.Equal(t, 0.5, got.ConfiguredCostMultiplier)
	assert.Equal(t, http.StatusAccepted, got.StatusCode)
	assert.EqualValues(t, 17, got.DurationMs)

	SetAttemptRecorderHook(func(string, autopilot.EndpointAttemptSummary) { panic("fixture observer failure") })
	assert.NotPanics(t, func() {
		recordAttemptCompleted(c, "fixture-attempt", "fixture-channel", "success", http.StatusOK, 1)
	})
}

func TestRoutingOutcomeKeepsTerminalAndAttemptFieldsDistinct(t *testing.T) {
	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	start := time.Unix(100, 0)
	recordAutopilotFirstByte(c, start.Add(4*time.Millisecond))
	httpbridge.SetValue(c, autopilotActualModelKey, "model-upstream")
	httpbridge.SetValue(c, autopilotActualEffortKey, "high")
	httpbridge.Text(c, http.StatusAccepted, "fixture success")
	result := MultiChannelAttemptResult{Handled: true, SuccessKey: "fixture-key"}

	success := buildRoutingOutcome(c, &scheduler.SelectionResult{}, result, true, true, start, 9*time.Millisecond)
	assert.True(t, success.Terminal)
	assert.True(t, success.Success)
	assert.True(t, success.ChannelFallback)
	assert.Equal(t, "success", success.Outcome)
	assert.Equal(t, http.StatusAccepted, success.StatusCode)
	assert.Equal(t, "model-upstream", success.ActualModel)
	assert.Equal(t, "high", success.ActualEffort)
	assert.EqualValues(t, 4, success.FirstByteLatencyMs)
	assert.EqualValues(t, 9, success.RequestDurationMs)

	result = MultiChannelAttemptResult{LastError: context.Canceled, FailoverError: &FailoverError{Status: http.StatusBadGateway}}
	attempt := buildRoutingOutcome(c, nil, result, false, true, start, 10*time.Millisecond)
	assert.False(t, attempt.Terminal)
	assert.False(t, attempt.Success)
	assert.False(t, attempt.ChannelFallback)
	assert.Equal(t, "cancelled", attempt.Outcome)
	assert.Equal(t, http.StatusBadGateway, attempt.StatusCode)
	assert.NoError(t, resetAutopilotAttemptTelemetry(c))
	assert.Zero(t, autopilotFirstByteLatency(c, start))
}
