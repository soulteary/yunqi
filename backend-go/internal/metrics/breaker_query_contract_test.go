package metrics

import (
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
)

func TestBreakerQueriesExcludeOpenKeysWhenAnotherKeyCanServe(t *testing.T) {
	manager := NewMetricsManagerWithConfig(10, 0.5)
	t.Cleanup(manager.Stop)
	const endpoint, sibling, service = "https://fixture.invalid", "https://sibling.invalid", "openai"
	const first, second, broken, newKey = "fixture-first", "fixture-second", "fixture-broken", "fixture-new"
	manager.RecordSuccess(endpoint, first, service, "fixture-model")
	manager.RecordFailure(endpoint, first, service, "fixture-model")
	manager.RecordSuccess(endpoint, first, service, "fixture-model")
	manager.RecordSuccess(endpoint, second, service, "fixture-model")
	manager.RecordFailure(endpoint, second, service, "fixture-model")
	for i := 0; i < 5; i++ {
		manager.RecordFailure(endpoint, broken, service, "")
	}

	require.False(t, manager.IsChannelHealthyWithKeys(endpoint, nil, service))
	require.Zero(t, manager.CalculateChannelFailureRate(endpoint, nil, service))
	require.True(t, manager.ShouldSuspendKey(endpoint, broken, service))
	require.False(t, manager.ShouldSuspendKey(endpoint, newKey, service))
	require.Zero(t, manager.CalculateKeyFailureRate(endpoint, newKey, service))
	require.InDelta(t, 1.0/3, manager.CalculateKeyFailureRate(endpoint, first, service), 1e-10)

	require.False(t, manager.IsChannelHealthyWithKeys(endpoint, []string{broken}, service))
	require.Equal(t, 1.0, manager.CalculateChannelFailureRate(endpoint, []string{broken}, service))
	require.True(t, manager.IsChannelHealthyWithKeys(endpoint, []string{broken, newKey}, service))
	require.Zero(t, manager.CalculateChannelFailureRate(endpoint, []string{broken, newKey}, service))
	require.True(t, manager.IsChannelHealthyWithKeys(endpoint, []string{first, second, broken}, service))
	require.InDelta(t, 2.0/5, manager.CalculateChannelFailureRate(endpoint, []string{first, second, broken}, service), 1e-10)
	require.False(t, manager.ShouldSuspendKey(sibling, broken, service))
}

func TestHalfOpenProbeReservationIsExclusiveAndEndpointScoped(t *testing.T) {
	manager := NewMetricsManager()
	t.Cleanup(manager.Stop)
	const first, second, key, service = "https://first.invalid", "https://second.invalid", "fixture-key", "claude"
	endpoints := []string{first, second}
	keys := []string{key}
	require.False(t, manager.HasProbeCandidateMultiURL(endpoints, keys, service))
	require.False(t, manager.TryAcquireProbe(first, key, service))

	manager.MoveKeyToHalfOpen(first, key, service)
	require.True(t, manager.HasProbeCandidateMultiURL(endpoints, keys, service))
	require.True(t, manager.TryAcquireProbe(first, key, service))
	require.False(t, manager.TryAcquireProbe(first, key, service))
	require.False(t, manager.HasProbeCandidateMultiURL(endpoints, keys, service))

	manager.ReleaseProbe(second, key, service)
	require.False(t, manager.TryAcquireProbe(first, key, service))
	manager.MoveKeyToHalfOpen(second, key, service)
	require.True(t, manager.HasProbeCandidateMultiURL(endpoints, keys, service))
	require.True(t, manager.TryAcquireProbe(second, key, service))
	require.False(t, manager.HasProbeCandidateMultiURL(endpoints, keys, service))

	manager.ReleaseProbe(first, key, service)
	require.True(t, manager.HasProbeCandidateMultiURL(endpoints, keys, service))
	require.True(t, manager.TryAcquireProbe(first, key, service))
	require.False(t, manager.TryAcquireProbe(second, key, service))
}

func TestSelectTopKeysKeepsRecentAndFillsByUsage(t *testing.T) {
	base := time.Date(2026, time.May, 13, 4, 0, 0, 0, time.UTC)
	infos := []KeyUsageInfo{
		{APIKey: "most recent", RequestCount: 1, LastUsedAt: new(base.Add(5 * time.Minute))},
		{APIKey: "recent four", RequestCount: 1, LastUsedAt: new(base.Add(4 * time.Minute))},
		{APIKey: "recent three", RequestCount: 1, LastUsedAt: new(base.Add(3 * time.Minute))},
		{APIKey: "recent two", RequestCount: 1, LastUsedAt: new(base.Add(2 * time.Minute))},
		{APIKey: "recent one", RequestCount: 1, LastUsedAt: new(base.Add(time.Minute))},
		{APIKey: "less used", RequestCount: 28, LastUsedAt: &base},
		{APIKey: "most used", RequestCount: 40},
		{APIKey: "unused"},
	}
	want := append([]KeyUsageInfo(nil), infos[:5]...)
	want = append(want, infos[6])
	require.Equal(t, want, SelectTopKeys(infos, 6))
	require.Equal(t, "less used", infos[5].APIKey)
	require.Equal(t, infos, SelectTopKeys(infos, 10))
}

func TestMetricsPromotionMergesPendingRequestsFromLegacyAliases(t *testing.T) {
	manager := NewMetricsManagerWithConfig(3, 0.5)
	t.Cleanup(manager.Stop)
	const endpoint, key, service = "https://fixture.invalid", "fixture-key", "openai"
	legacy := GenerateMetricsKey(endpoint, key)
	alias := GenerateMetricsKey(endpoint+"/", key)
	identity := GenerateMetricsIdentityKey(endpoint, key, service)
	now := time.Now()
	retryAt := now.Add(time.Hour)
	func() {
		manager.mu.Lock()
		defer manager.mu.Unlock()
		manager.keyMetrics[legacy] = &KeyMetrics{
			MetricsKey: legacy, BaseURL: endpoint, RequestCount: 2, SuccessCount: 1, FailureCount: 1,
			ActiveRequests: 1, CircuitState: CircuitStateHalfOpen,
			recentResults: []bool{true, false}, breakerResults: []bool{true, false},
			requestHistory: []RequestRecord{{Timestamp: now, Model: "first pending"}}, pendingHistoryIdx: map[uint64]int{11: 0},
		}
		manager.keyMetrics[alias] = &KeyMetrics{
			MetricsKey: alias, BaseURL: endpoint + "/", RequestCount: 2, SuccessCount: 1, FailureCount: 1,
			ActiveRequests: 1, CircuitState: CircuitStateOpen, CircuitBrokenAt: &now, NextRetryAt: &retryAt,
			ConsecutiveFailures: 2, BackoffLevel: 2, HalfOpenSuccesses: 1, ProbeInFlight: true,
			recentResults: []bool{true, false}, breakerResults: []bool{true, false}, breakerFailureModels: map[string]struct{}{"historical model": {}},
			requestHistory: []RequestRecord{{Timestamp: now, Model: "second pending"}}, pendingHistoryIdx: map[uint64]int{22: 0},
		}
		merged := manager.getOrCreateKey(endpoint, key, service)
		require.Equal(t, identity, merged.MetricsKey)
		require.Equal(t, endpoint+"/v1", merged.BaseURL)
		require.NotContains(t, manager.keyMetrics, legacy)
		require.NotContains(t, manager.keyMetrics, alias)
		require.EqualValues(t, 4, merged.RequestCount)
		require.EqualValues(t, 2, merged.ActiveRequests)
		require.Equal(t, CircuitStateOpen, merged.CircuitState)
		require.Equal(t, &retryAt, merged.NextRetryAt)
		require.True(t, merged.ProbeInFlight)
		require.Equal(t, []bool{false, true, false}, merged.recentResults)
		require.Equal(t, []bool{false, true, false}, merged.breakerResults)
		require.Contains(t, merged.breakerFailureModels, "historical model")
		require.Equal(t, map[uint64]int{11: 0, 22: 1}, merged.pendingHistoryIdx)
	}()

	manager.RecordRequestFinalizeSuccess(endpoint, key, service, 22, &types.Usage{InputTokens: 50, OutputTokens: 8})
	manager.RecordRequestFinalizeFailureWithClass(endpoint, key, service, 11, FailureClassQuota)
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	merged := manager.keyMetrics[identity]
	require.Empty(t, merged.pendingHistoryIdx)
	require.Len(t, merged.requestHistory, 2)
	require.Equal(t, "first pending", merged.requestHistory[0].Model)
	require.Equal(t, FailureClassQuota, merged.requestHistory[0].FailureClass)
	require.Equal(t, "second pending", merged.requestHistory[1].Model)
	require.True(t, merged.requestHistory[1].Success)
	require.EqualValues(t, 50, merged.requestHistory[1].InputTokens)
	require.EqualValues(t, 8, merged.requestHistory[1].OutputTokens)
}
