package scheduler

import (
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
)

func TestSchedulerMetricsResetSeparatesCircuitHistoryAndProtocolScopes(t *testing.T) {
	const primary = "https://primary.example.test/v1"
	const backup = "https://backup.example.test/v1"
	const fixtureKey = "fixture-active"
	const unrelated = "fixture-unrelated"
	const service = "openai"
	channel := config.UpstreamConfig{
		ChannelUID: "reset-fixture", BaseURL: primary, BaseURLs: []string{primary, backup},
		ServiceType: service, APIKeys: []string{fixtureKey}, Status: "active",
	}
	scheduler, cleanup := createTestScheduler(t, config.Config{
		ChatUpstream: []config.UpstreamConfig{channel},
	})
	t.Cleanup(cleanup)
	manager := scheduler.GetChatMetricsManager()
	recorder := scheduler.GetResponsesMetricsManager()

	for _, url := range []string{primary, backup} {
		for i := 0; i < 6; i++ {
			model := []string{"fixture-a", "fixture-b"}[i%2]
			scheduler.RecordFailure(url, fixtureKey, service, model, ChannelKindChat)
		}
	}
	scheduler.RecordFailure(primary, unrelated, service, "fixture-a", ChannelKindChat)
	scheduler.RecordSuccessWithUsage(primary, fixtureKey, service, "fixture-a", &types.Usage{InputTokens: 5}, ChannelKindResponses)
	scheduler.RecordRequestStart(primary, fixtureKey, service, ChannelKindResponses)
	require.EqualValues(t, 1, recorder.GetKeyMetrics(primary, fixtureKey, service).ActiveRequests)
	scheduler.RecordRequestEnd(primary, fixtureKey, service, ChannelKindResponses)
	require.Zero(t, recorder.GetKeyMetrics(primary, fixtureKey, service).ActiveRequests)

	failures := manager.GetKeyMetrics(primary, fixtureKey, service).ConsecutiveFailures
	require.Positive(t, failures)
	require.Equal(t, metrics.CircuitStateOpen, manager.GetKeyMetrics(primary, fixtureKey, service).CircuitState)
	scheduler.ResetChannelMetrics(9, ChannelKindChat)
	require.Equal(t, failures, manager.GetKeyMetrics(primary, fixtureKey, service).ConsecutiveFailures)
	scheduler.ResetChannelMetrics(0, ChannelKindChat)
	for _, url := range []string{primary, backup} {
		got := manager.GetKeyMetrics(url, fixtureKey, service)
		require.NotNil(t, got)
		require.EqualValues(t, 6, got.RequestCount)
		require.EqualValues(t, 6, got.FailureCount)
		require.Nil(t, got.CircuitBrokenAt)
		require.Nil(t, got.NextRetryAt)
		require.Equal(t, metrics.CircuitStateClosed, got.CircuitState)
	}
	require.EqualValues(t, 1, manager.GetKeyMetrics(primary, unrelated, service).ConsecutiveFailures)
	require.EqualValues(t, 1, recorder.GetKeyMetrics(primary, fixtureKey, service).SuccessCount)

	scheduler.ResetKeyMetrics(primary, fixtureKey, service, ChannelKindChat)
	require.Zero(t, manager.GetKeyMetrics(primary, fixtureKey, service).RequestCount)
	require.EqualValues(t, 6, manager.GetKeyMetrics(backup, fixtureKey, service).RequestCount)
	require.EqualValues(t, 1, recorder.GetKeyMetrics(primary, fixtureKey, service).RequestCount)
}
