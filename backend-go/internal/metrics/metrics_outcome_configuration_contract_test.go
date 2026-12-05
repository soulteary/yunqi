package metrics

import (
	"testing"

	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
)

func TestCircuitConfigAppliesTimeoutBoundsAndKeepsExplicitValues(t *testing.T) {
	manager := NewMetricsManager()
	t.Cleanup(manager.Stop)
	for _, tc := range []struct {
		name         string
		params, want CircuitBreakerParams
	}{
		{"minimums and defaults", CircuitBreakerParams{}, CircuitBreakerParams{
			WindowSize: 3, FailureThreshold: 0.5, ConsecutiveFailuresThreshold: defaultConsecutiveRetryableFailuresThreshold,
			StreamFirstContentTimeoutMs: 5000, StreamInactivityTimeoutMs: 1000, StreamToolCallIdleTimeoutMs: 30000,
		}},
		{"upper timeout limits", CircuitBreakerParams{
			WindowSize: 6, FailureThreshold: 2, ConsecutiveFailuresThreshold: 4,
			StreamFirstContentTimeoutMs: 600000, StreamInactivityTimeoutMs: 240000, StreamToolCallIdleTimeoutMs: 600000,
		}, CircuitBreakerParams{
			WindowSize: 6, FailureThreshold: 0.5, ConsecutiveFailuresThreshold: 4,
			StreamFirstContentTimeoutMs: 300000, StreamInactivityTimeoutMs: 180000, StreamToolCallIdleTimeoutMs: 300000,
		}},
		{"valid values", CircuitBreakerParams{
			WindowSize: 12, FailureThreshold: 0.3, ConsecutiveFailuresThreshold: 5,
			StreamFirstContentTimeoutMs: 25000, StreamInactivityTimeoutMs: 15000, StreamToolCallIdleTimeoutMs: 65000,
		}, CircuitBreakerParams{
			WindowSize: 12, FailureThreshold: 0.3, ConsecutiveFailuresThreshold: 5,
			StreamFirstContentTimeoutMs: 25000, StreamInactivityTimeoutMs: 15000, StreamToolCallIdleTimeoutMs: 65000,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager.UpdateCircuitBreakerConfig(tc.params)
			require.Equal(t, tc.want, manager.GetCircuitBreakerConfig())
			require.Equal(t, tc.want.WindowSize, manager.GetWindowSize())
			require.Equal(t, tc.want.FailureThreshold, manager.GetFailureThreshold())
			require.Equal(t, tc.want.ConsecutiveFailuresThreshold, manager.GetConsecutiveRetryableFailuresThreshold())
		})
	}
}

func TestMetricsFinalizationWithoutPendingHistoryCountsOutcomesAndIgnoresUnknownCancel(t *testing.T) {
	manager := NewMetricsManager()
	t.Cleanup(manager.Stop)
	const endpoint, service = "https://provider.example.test", "claude"
	for _, key := range []string{"fixture-success-first", "fixture-failure-first"} {
		t.Run(key, func(t *testing.T) {
			successFirst := key == "fixture-success-first"
			usage := &types.Usage{InputTokens: 7, OutputTokens: 3}
			manager.RecordRequestFinalizeOutcome(endpoint, key, service, 1000, successFirst, FailureClassNonRetryable, usage)
			manager.RecordRequestFinalizeOutcome(endpoint, key, service, 1001, !successFirst, FailureClassNonRetryable, usage)
			manager.RecordRequestFinalizeClientCancel(endpoint, key, service, 1002)
			got := manager.GetKeyMetrics(endpoint, key, service)
			require.NotNil(t, got)
			require.EqualValues(t, 2, got.RequestCount)
			require.EqualValues(t, 1, got.SuccessCount)
			require.EqualValues(t, 1, got.FailureCount)
			require.Equal(t, CircuitStateClosed, got.CircuitState)
		})
	}
	manager.RecordRequestFinalizeClientCancel(endpoint, "fixture-unknown", service, 1002)
	require.Nil(t, manager.GetKeyMetrics(endpoint, "fixture-unknown", service))
}
