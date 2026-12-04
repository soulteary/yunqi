package scheduler

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/ratelimit"
	"github.com/stretchr/testify/require"
)

func TestSchedulerLogCleanupPreservesSharedAndOtherProtocolBuckets(t *testing.T) {
	const primary, backup = "https://primary.invalid", "https://backup.invalid"
	const shared, active, historical = "fixture-shared", "fixture-active", "fixture-retired"
	const service = "openai"
	scheduler, cleanup := createTestScheduler(t, config.Config{Upstream: []config.UpstreamConfig{{
		Name: "survivor", ChannelUID: "fixture-remaining", BaseURL: primary, APIKeys: []string{shared}, ServiceType: service,
	}}})
	t.Cleanup(cleanup)
	removed := &config.UpstreamConfig{
		Name: "removed", ChannelUID: "fixture-removed", BaseURLs: []string{primary, backup},
		APIKeys: []string{shared, active}, HistoricalAPIKeys: []string{historical}, ServiceType: service,
	}
	messages := scheduler.GetChannelLogStore(ChannelKindMessages)
	responses := scheduler.GetChannelLogStore(ChannelKindResponses)
	now := time.Now()
	sharedKey := metrics.GenerateMetricsIdentityKey(primary, shared, service)
	activeKey := metrics.GenerateMetricsIdentityKey(primary, active, service)
	backupKey := metrics.GenerateMetricsIdentityKey(backup, shared, service)
	legacyKey := metrics.GenerateMetricsKey(backup+"/", historical)
	for _, key := range []string{sharedKey, activeKey, backupKey, legacyKey} {
		messages.Record(key, &metrics.ChannelLog{RequestID: key, Timestamp: now})
		responses.Record(key, &metrics.ChannelLog{RequestID: key, Timestamp: now})
	}

	scheduler.DeleteChannelLogs(nil, ChannelKindMessages)
	require.Len(t, messages.Get(activeKey), 1)
	scheduler.DeleteChannelLogs(removed, ChannelKindMessages)
	require.Len(t, messages.Get(sharedKey), 1)
	require.Empty(t, messages.Get(activeKey))
	require.Empty(t, messages.Get(backupKey))
	require.Empty(t, messages.Get(legacyKey))
	for _, key := range []string{sharedKey, activeKey, backupKey, legacyKey} {
		require.Len(t, responses.Get(key), 1)
	}
	survivor := scheduler.configManager.GetConfig().Upstream[0]
	scheduler.DeleteChannelLogs(&survivor, ChannelKindMessages)
	require.Len(t, messages.Get(sharedKey), 1)
}

func TestSchedulerScopedCooldownExpiresWithoutLoadShedding(t *testing.T) {
	const group = "fixture-quota-group"
	manager := ratelimit.NewManager()
	scheduler := &ChannelScheduler{rateLimitManager: manager}
	start := time.Now()
	manager.SetCooldownScoped("Messages", 0, group, time.Second, start)

	deferRequest, ratio, cooling := scheduler.ShouldDeferForRateLimit(ChannelKindMessages, 0, group, ratelimit.Config{}, start)
	require.True(t, deferRequest)
	require.Equal(t, 1.0, ratio)
	require.True(t, cooling)
	deferRequest, _, cooling = scheduler.ShouldDeferForRateLimit(ChannelKindMessages, 0, "other-group", ratelimit.Config{}, start)
	require.False(t, deferRequest)
	require.False(t, cooling)
	deferRequest, _, cooling = scheduler.ShouldDeferForRateLimit(ChannelKindMessages, 0, "", ratelimit.Config{}, start)
	require.False(t, deferRequest)
	require.False(t, cooling)
	deferRequest, ratio, cooling = scheduler.ShouldDeferForRateLimit(ChannelKindMessages, 0, group, ratelimit.Config{}, start.Add(time.Second))
	require.False(t, deferRequest)
	require.Zero(t, ratio)
	require.False(t, cooling)
	require.Empty(t, scheduler.loadShedStates)
}

func TestSchedulerLoadSheddingReaperPreservesExistingRecoveryTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		old := time.Now().Add(-time.Second)
		scheduler := &ChannelScheduler{
			loadShedStopCh: make(chan struct{}),
			loadShedStates: map[string]rateLimitLoadShedState{
				"started":  {shedding: true, lowSince: old},
				"pending":  {shedding: true},
				"inactive": {},
			},
		}
		scheduler.Start()
		defer scheduler.Stop()
		synctest.Wait()
		time.Sleep(30 * time.Second)
		synctest.Wait()
		scheduler.loadShedMu.Lock()
		defer scheduler.loadShedMu.Unlock()
		require.NotContains(t, scheduler.loadShedStates, "inactive")
		require.Equal(t, old, scheduler.loadShedStates["started"].lowSince)
		require.Equal(t, time.Now(), scheduler.loadShedStates["pending"].lowSince)
		require.True(t, scheduler.loadShedStates["pending"].shedding)
	})
}
