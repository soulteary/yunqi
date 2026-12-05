package metrics

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
)

func TestGlobalMetricsHistoryKeepsHourBoundariesAndOutcomes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := NewMetricsManager()
		t.Cleanup(manager.Stop)
		time.Sleep(90 * time.Minute)
		bucket := time.Now().Truncate(time.Hour)
		usage := &types.Usage{InputTokens: 7, OutputTokens: 3, CacheReadInputTokens: 2, CacheCreationInputTokens: 1}
		for _, rec := range []struct {
			offset time.Duration
			model  string
			usage  *types.Usage
		}{
			{-time.Minute, "before", usage}, {0, "at start", usage},
			{15 * time.Minute, "fixture-model", usage}, {19 * time.Minute, "fixture-model", nil},
			{time.Hour, "at end", usage},
		} {
			const endpoint, key, protocol = "https://fixture.example.test", "fixture-key", "claude"
			id := manager.RecordRequestConnectedAt(endpoint, key, protocol, rec.model, bucket.Add(rec.offset))
			manager.RecordRequestFinalizeOutcome(endpoint, key, protocol, id, rec.usage != nil, FailureClassNonRetryable, rec.usage)
		}
		result := manager.GetGlobalHistoricalStatsWithTokens(30*time.Minute, time.Hour)
		assertGlobalMetricBucket(t, result, bucket)
		invalid := manager.GetGlobalHistoricalStatsWithTokens(30*time.Minute, 0)
		require.Empty(t, invalid.DataPoints)
		require.Equal(t, "30m0s", invalid.Summary.Duration)
	})
}

func assertGlobalMetricBucket(t *testing.T, result GlobalStatsHistoryResponse, start time.Time) {
	t.Helper()
	require.EqualValues(t, 2, result.Summary.TotalRequests)
	require.EqualValues(t, 1, result.Summary.TotalSuccess)
	require.EqualValues(t, 1, result.Summary.TotalFailure)
	require.EqualValues(t, 7, result.Summary.TotalInputTokens)
	require.EqualValues(t, 3, result.Summary.TotalOutputTokens)
	require.EqualValues(t, 2, result.Summary.TotalCacheReadTokens)
	require.EqualValues(t, 1, result.Summary.TotalCacheCreationTokens)
	require.Equal(t, 50.0, result.Summary.AvgSuccessRate)
	require.Len(t, result.DataPoints, 2)
	require.Equal(t, start.Add(time.Hour), result.DataPoints[0].Timestamp)
	require.EqualValues(t, 2, result.DataPoints[0].RequestCount)
	require.Zero(t, result.DataPoints[1].RequestCount)
	require.Len(t, result.ModelDataPoints, 1)
	require.Contains(t, result.ModelDataPoints, "fixture-model")
}

func TestChannelAggregatedMetricsRetainsLatestTimesAndWorstActiveBreaker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := NewMetricsManagerWithConfig(10, 0.5)
		t.Cleanup(manager.Stop)
		const endpoint, service = "https://fixture.example.test", "claude"
		manager.RecordSuccess(endpoint, "healthy", service, "fixture-model")
		time.Sleep(time.Second)
		for i := 0; i < 5; i++ {
			manager.RecordFailure(endpoint, "open", service, "")
		}
		failed := time.Now()
		time.Sleep(time.Second)
		manager.RecordSuccess(endpoint, "newest", service, "fixture-model")
		latest := time.Now()
		manager.RecordSuccess(endpoint, "excluded", service, "fixture-model")
		metrics := manager.GetChannelAggregatedMetrics(8, endpoint, []string{"healthy", "open", "newest"}, service)
		require.Equal(t, 8, metrics.ChannelIndex)
		require.EqualValues(t, 7, metrics.RequestCount)
		require.EqualValues(t, 2, metrics.SuccessCount)
		require.EqualValues(t, 5, metrics.FailureCount)
		require.Equal(t, CircuitStateOpen, metrics.CircuitState)
		require.NotNil(t, metrics.LastSuccessAt)
		require.NotNil(t, metrics.LastFailureAt)
		require.Equal(t, latest, *metrics.LastSuccessAt)
		require.Equal(t, failed, *metrics.LastFailureAt)
		require.NotNil(t, metrics.NextRetryAt)
		require.NotNil(t, metrics.CircuitBrokenAt)
	})
}
