package metrics

import (
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
)

const (
	historyPrimary   = "https://primary.example.test"
	historySecondary = "https://secondary.example.test"
	historyKey       = "sk-history-active"
	historyIdleKey   = "sk-history-unused"
	historyService   = "openai"
	historyModel     = "gpt-4o"
	historyDuration  = 2 * time.Hour
	historyInterval  = time.Hour
)

func historyFixture(t *testing.T) (*MetricsManager, time.Time) {
	t.Helper()
	manager := NewMetricsManager()
	t.Cleanup(manager.Stop)
	bucketStart := time.Now().Truncate(historyInterval).Add(-historyInterval)
	stamp := bucketStart.Add(15 * time.Minute)
	usage := &types.Usage{
		InputTokens: 15, OutputTokens: 7,
		CacheCreationInputTokens: 3, CacheReadInputTokens: 2,
	}
	for _, event := range []struct {
		url, key, model string
		stamp           time.Time
		usage           *types.Usage
	}{
		{historyPrimary, historyKey, historyModel, stamp, usage},
		{historySecondary, historyKey, historyModel, stamp, nil},
		{historyPrimary, historyKey, "", stamp, usage},
		{historyPrimary, historyKey, "aged-model", stamp.Add(-24 * time.Hour), usage},
		{historyPrimary, "sk-history-inactive", "inactive-key-model", stamp, nil},
	} {
		id := manager.RecordRequestConnectedAt(event.url, event.key, historyService, event.model, event.stamp)
		manager.RecordRequestFinalizeOutcome(event.url, event.key, historyService, id, event.usage != nil, FailureClassRetryable, event.usage)
	}
	return manager, bucketStart
}

func TestChannelHistoryCountsActiveKeysAcrossEndpoints(t *testing.T) {
	manager, bucket := historyFixture(t)
	urls := []string{historyPrimary, historySecondary}
	keys := []string{historyKey, historyIdleKey}

	for _, tt := range []struct {
		name   string
		points []HistoryDataPoint
		want   HistoryDataPoint
	}{
		{
			name:   "single endpoint and active keys",
			points: manager.GetHistoricalStats(historyPrimary, keys, historyService, historyDuration, historyInterval),
			want:   HistoryDataPoint{Timestamp: bucket, RequestCount: 2, SuccessCount: 2, SuccessRate: 100, InputTokens: 30, OutputTokens: 14, CacheCreationTokens: 6, CacheReadTokens: 4},
		},
		{
			name:   "both endpoints and active keys",
			points: manager.GetHistoricalStatsMultiURL(urls, keys, historyService, historyDuration, historyInterval),
			want:   HistoryDataPoint{Timestamp: bucket, RequestCount: 3, SuccessCount: 2, FailureCount: 1, SuccessRate: 2.0 / 3 * 100, InputTokens: 30, OutputTokens: 14, CacheCreationTokens: 6, CacheReadTokens: 4},
		},
		{
			name:   "all keys",
			points: manager.GetAllKeysHistoricalStats(historyDuration, historyInterval),
			want:   HistoryDataPoint{Timestamp: bucket, RequestCount: 4, SuccessCount: 2, FailureCount: 2, SuccessRate: 50, InputTokens: 30, OutputTokens: 14, CacheCreationTokens: 6, CacheReadTokens: 4},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.Len(t, tt.points, 3)
			found := false
			for i, point := range tt.points {
				if i > 0 {
					require.Equal(t, historyInterval, point.Timestamp.Sub(tt.points[i-1].Timestamp))
				}
				if point.Timestamp.Equal(bucket) {
					found = true
					require.InDelta(t, tt.want.SuccessRate, point.SuccessRate, 0.001)
					point.SuccessRate = tt.want.SuccessRate
					require.Equal(t, tt.want, point)
				} else {
					require.Equal(t, HistoryDataPoint{Timestamp: point.Timestamp}, point)
				}
			}
			require.True(t, found, "expected bucket starting at %v", bucket)
		})
	}
	require.Empty(t, manager.GetHistoricalStats(historyPrimary, keys, historyService, historyDuration, 0))
	require.Empty(t, manager.GetHistoricalStatsMultiURL(nil, keys, historyService, historyDuration, historyInterval))
	require.Empty(t, manager.GetAllKeysHistoricalStats(0, historyInterval))
}

func TestKeyHistoryIncludesEmptyBucketsForUnusedCredentials(t *testing.T) {
	manager, bucket := historyFixture(t)
	urls := []string{historyPrimary, historySecondary}
	end := bucket.Add(historyInterval)

	for _, tt := range []struct {
		name   string
		points []KeyHistoryDataPoint
		want   KeyHistoryDataPoint
	}{
		{
			name:   "single endpoint",
			points: manager.GetKeyHistoricalStats(historyPrimary, historyKey, historyService, historyDuration, historyInterval),
			want:   KeyHistoryDataPoint{Timestamp: end, RequestCount: 2, SuccessCount: 2, SuccessRate: 100, InputTokens: 30, OutputTokens: 14, CacheCreationInputTokens: 6, CacheReadInputTokens: 4},
		},
		{
			name:   "both endpoints",
			points: manager.GetKeyHistoricalStatsMultiURL(urls, historyKey, historyService, historyDuration, historyInterval),
			want:   KeyHistoryDataPoint{Timestamp: end, RequestCount: 3, SuccessCount: 2, FailureCount: 1, SuccessRate: 2.0 / 3 * 100, InputTokens: 30, OutputTokens: 14, CacheCreationInputTokens: 6, CacheReadInputTokens: 4},
		},
		{
			name:   "unused key on one endpoint",
			points: manager.GetKeyHistoricalStats(historyPrimary, historyIdleKey, historyService, historyDuration, historyInterval),
			want:   KeyHistoryDataPoint{Timestamp: end},
		},
		{
			name:   "unused key on both endpoints",
			points: manager.GetKeyHistoricalStatsMultiURL(urls, historyIdleKey, historyService, historyDuration, historyInterval),
			want:   KeyHistoryDataPoint{Timestamp: end},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.Len(t, tt.points, 3)
			found := false
			for _, point := range tt.points {
				if point.Timestamp.Equal(end) {
					found = true
					require.InDelta(t, tt.want.SuccessRate, point.SuccessRate, 0.001)
					point.SuccessRate = tt.want.SuccessRate
					require.Equal(t, tt.want, point)
				} else {
					require.Equal(t, KeyHistoryDataPoint{Timestamp: point.Timestamp}, point)
				}
			}
			require.True(t, found, "expected bucket ending at %v", end)
		})
	}
	require.Empty(t, manager.GetKeyHistoricalStats(historyPrimary, historyKey, historyService, 0, historyInterval))
	require.Empty(t, manager.GetKeyHistoricalStatsMultiURL(nil, historyKey, historyService, historyDuration, historyInterval))
}

func TestHistorySeparatesModelsAndExpiresOldRequests(t *testing.T) {
	manager, bucket := historyFixture(t)
	require.Empty(t, manager.GetKeyModelHistoricalStatsMultiURL(nil, historyKey, historyService, historyDuration, historyInterval))
	require.Empty(t, manager.GetModelStatsHistory(0, historyInterval))

	byKey := manager.GetKeyModelHistoricalStatsMultiURL([]string{historyPrimary, historySecondary}, historyKey, historyService, historyDuration, historyInterval)
	require.Len(t, byKey, 2)
	require.Len(t, byKey[historyModel], 3)
	require.Len(t, byKey["unknown"], 3)
	end := bucket.Add(historyInterval)
	modelPoints := byKey[historyModel]
	index := historyBucketIndex(t, end, modelPoints[0].Timestamp, len(modelPoints))
	point := modelPoints[index]
	require.EqualValues(t, 2, point.RequestCount)
	require.EqualValues(t, 1, point.SuccessCount)
	require.EqualValues(t, 1, point.FailureCount)
	require.EqualValues(t, 15, point.InputTokens)
	require.EqualValues(t, 7, point.OutputTokens)
	require.Zero(t, byKey["unknown"][index].CostUSD)
	require.EqualValues(t, 1, byKey["unknown"][index].RequestCount)

	global := manager.GetModelStatsHistory(historyDuration, historyInterval)
	require.Len(t, global, 2)
	require.Len(t, global[historyModel], 3)
	require.Len(t, global["inactive-key-model"], 3)
	globalPoint := global[historyModel][historyBucketIndex(t, bucket, global[historyModel][0].Timestamp, len(global[historyModel]))]
	require.EqualValues(t, 2, globalPoint.RequestCount)
	require.EqualValues(t, 3, globalPoint.CacheCreationTokens)
	require.EqualValues(t, 2, globalPoint.CacheReadTokens)
}

func historyBucketIndex(t *testing.T, bucket, start time.Time, size int) int {
	t.Helper()
	index := int(bucket.Sub(start) / historyInterval)
	require.GreaterOrEqual(t, index, 0)
	require.Less(t, index, size)
	return index
}

func TestChannelAggregatedUsageCountsOnlySelectedCredentials(t *testing.T) {
	manager, _ := historyFixture(t)
	keys := []string{historyIdleKey, "sk-history-inactive", historyKey}
	channel := manager.GetChannelAggregatedMetrics(7, historyPrimary, []string{historyKey, historyIdleKey}, historyService)
	require.Equal(t, 7, channel.ChannelIndex)
	require.EqualValues(t, 3, channel.RequestCount)
	require.EqualValues(t, 3, channel.SuccessCount)
	require.Zero(t, channel.FailureCount)
	require.NotNil(t, channel.LastSuccessAt)
	require.Nil(t, channel.LastFailureAt)

	for _, tt := range []struct {
		name  string
		usage []KeyUsageInfo
		count int64
	}{
		{"single endpoint", manager.GetChannelKeyUsageInfo(historyPrimary, keys, historyService), 3},
		{"two endpoints", manager.GetChannelKeyUsageInfoMultiURL([]string{historyPrimary, historySecondary}, keys, historyService), 4},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.Len(t, tt.usage, 3)
			require.Equal(t, "sk-history-inactive", tt.usage[0].APIKey)
			require.Equal(t, historyKey, tt.usage[1].APIKey)
			require.Equal(t, tt.count, tt.usage[1].RequestCount)
			require.Equal(t, historyIdleKey, tt.usage[2].APIKey)
			require.Empty(t, tt.usage[2].LastUsedAt)
			require.Zero(t, tt.usage[2].RequestCount)
		})
	}
	require.Empty(t, manager.GetChannelKeyUsageInfoMultiURL(nil, keys, historyService))
}
