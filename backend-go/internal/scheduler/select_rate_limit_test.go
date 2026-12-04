package scheduler

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/keypool"
	"github.com/soulteary/yunqi/internal/ratelimit"
	"github.com/stretchr/testify/require"
)

func TestSchedulerRateLimitHotRespectsCredentialScopes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const index = 2
		manager := ratelimit.NewManager()
		defer manager.Stop()
		scheduler := &ChannelScheduler{rateLimitManager: manager}
		upstream := &config.UpstreamConfig{
			APIKeys: []string{"fixture-a", "fixture-b", "fixture-c"},
			APIKeyConfigs: []config.APIKeyConfig{
				{Key: "fixture-a", QuotaGroup: "shared", Models: []string{"fixture-model"}},
				{Key: "fixture-b", QuotaGroup: "shared", Models: []string{"fixture-model"}},
				{Key: "fixture-c", QuotaGroup: "separate", Models: []string{"fixture-model", "alternate-model"}},
			},
		}
		shared := keypool.LimiterScopeFor("fixture-a", upstream.APIKeyConfigs[0])
		separate := keypool.LimiterScopeFor("fixture-c", upstream.APIKeyConfigs[2])
		require.NotEqual(t, shared, separate)

		scheduler.MarkLimiterScopeCooldown(ChannelKindMessages, index, shared, time.Second)
		deferred, ratio, scope, cooling := scheduler.channelRateLimitSoftDeferred(upstream, ChannelKindMessages, index, "fixture-model", time.Now())
		require.False(t, deferred)
		require.Zero(t, ratio)
		require.Equal(t, separate, scope)
		require.False(t, cooling)
		require.False(t, scheduler.IsChannelRateLimitHot(ChannelKindMessages, index, upstream, "fixture-model"))

		scheduler.MarkLimiterScopeCooldown(ChannelKindMessages, index, separate, 2*time.Second)
		deferred, ratio, scope, cooling = scheduler.channelRateLimitSoftDeferred(upstream, ChannelKindMessages, index, "fixture-model", time.Now())
		require.True(t, deferred)
		require.Equal(t, 1.0, ratio)
		require.Equal(t, shared, scope)
		require.True(t, cooling)
		require.True(t, scheduler.IsChannelRateLimitHot(ChannelKindMessages, index, upstream, "fixture-model"))
		require.False(t, scheduler.IsChannelRateLimitHot(ChannelKindResponses, index, upstream, "fixture-model"))
		require.False(t, scheduler.IsChannelRateLimitHot(ChannelKindMessages, index, upstream, "unlisted-model"))

		time.Sleep(time.Second)
		require.False(t, scheduler.IsChannelRateLimitHot(ChannelKindMessages, index, upstream, "fixture-model"))
		require.True(t, scheduler.IsChannelRateLimitHot(ChannelKindMessages, index, upstream, "alternate-model"))
		scheduler.MarkLimiterScopeCooldown(ChannelKindMessages, index, "", time.Second)
		require.True(t, scheduler.IsChannelRateLimitHot(ChannelKindMessages, index, upstream, "unlisted-model"))
		require.False(t, scheduler.IsChannelRateLimitHot(ChannelKindMessages, index+1, upstream, "fixture-model"))
		time.Sleep(time.Second)
		scheduler.MarkLimiterScopeCooldown(ChannelKindMessages, index, shared, 0)
		require.False(t, scheduler.IsChannelRateLimitHot(ChannelKindMessages, index, upstream, "alternate-model"))
	})
}

func TestSchedulerRateLimitMiddleWatermarkPreservesShedding(t *testing.T) {
	const index = 1
	const scope = "fixture-scope"
	manager := ratelimit.NewManager()
	t.Cleanup(manager.Stop)
	scheduler := &ChannelScheduler{rateLimitManager: manager}
	cfg := ratelimit.Config{MaxConcurrent: 10}
	limiter := manager.GetOrCreateScoped("Messages", index, scope, cfg)
	start := time.Now()
	releases := make([]func(), 0, 5)
	for range 5 {
		release, err := limiter.Acquire(context.Background(), time.Second, start)
		require.NoError(t, err)
		releases = append(releases, release)
	}

	deferred, ratio, cooling := scheduler.ShouldDeferForRateLimit(ChannelKindMessages, index, scope, cfg, time.Time{})
	require.True(t, deferred)
	require.Equal(t, 0.5, ratio)
	require.False(t, cooling)

	releases[0]()
	deferred, ratio, cooling = scheduler.ShouldDeferForRateLimit(ChannelKindMessages, index, scope, cfg, start.Add(rateLimitLoadShedRecovery))
	require.True(t, deferred)
	require.Equal(t, 0.4, ratio)
	require.False(t, cooling)

	for _, release := range releases[1:] {
		release()
	}
	lowSince := start.Add(rateLimitLoadShedRecovery + time.Second)
	for _, now := range []time.Time{lowSince, lowSince.Add(rateLimitLoadShedRecovery - time.Nanosecond)} {
		deferred, ratio, cooling = scheduler.ShouldDeferForRateLimit(ChannelKindMessages, index, scope, cfg, now)
		require.True(t, deferred)
		require.Zero(t, ratio)
		require.False(t, cooling)
	}
	deferred, ratio, cooling = scheduler.ShouldDeferForRateLimit(ChannelKindMessages, index, scope, cfg, lowSince.Add(rateLimitLoadShedRecovery))
	require.False(t, deferred)
	require.Zero(t, ratio)
	require.False(t, cooling)
}
