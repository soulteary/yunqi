package ratelimit

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRateLimitWindowRefillsAfterWaitingAndHonorsCancellation(t *testing.T) {
	for _, mode := range []struct {
		name   string
		wait   time.Duration
		cancel bool
		want   error
	}{
		{"refill", 2 * time.Second, false, nil},
		{"deadline", time.Second, false, ErrWindowFull},
		{"cancellation", 2 * time.Second, true, context.Canceled},
	} {
		t.Run(mode.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				clockStart := time.Now()
				limiter := NewChannelLimiter(Config{RPM: 1, WindowSeconds: 1, MaxConcurrent: 1}, clockStart)
				firstRelease, err := limiter.Acquire(t.Context(), 0, clockStart)
				require.NoError(t, err)
				firstRelease()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				result := make(chan error, 1)
				go func() {
					release, err := limiter.Acquire(ctx, mode.wait, clockStart)
					release()
					result <- err
				}()
				synctest.Wait()
				require.Zero(t, limiter.Status(time.Now()).ActiveRequests)
				if mode.cancel {
					cancel()
				}
				require.ErrorIs(t, <-result, mode.want)
				require.Zero(t, limiter.Status(time.Now()).ActiveRequests)
				if mode.want == nil {
					require.Greater(t, time.Since(clockStart), time.Second)
					require.Equal(t, 1, limiter.Status(time.Now()).WindowSize)
				}
			})
		})
	}
}

func TestRateLimitWaitingDiscoveredRPMHandsOffToExplicitSharedConfig(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		limiter := NewChannelLimiter(Config{}, now)
		require.True(t, limiter.SetDiscoveredRPM(1))
		release, err := limiter.AcquireDiscovered(t.Context(), 0, now)
		require.NoError(t, err)
		release()
		result := make(chan error, 1)
		go func() {
			release, err := limiter.AcquireDiscovered(t.Context(), 65*time.Second, now)
			release()
			result <- err
		}()
		synctest.Wait()
		limiter.UpdateConfig(Config{RPM: 2, WindowSeconds: 60})
		time.Sleep(time.Minute)
		require.NoError(t, <-result)
		require.True(t, limiter.IsExplicitRPM())
		require.Equal(t, 2, limiter.GetRPM())
		require.Empty(t, limiter.Status(time.Now().Add(time.Nanosecond)).ActiveRequests)
	})
}

func TestRateLimitLearnedConcurrencyYieldsToConfiguredAndCanBeCleared(t *testing.T) {
	var missing *ChannelLimiter
	require.False(t, missing.IsExplicitMaxConcurrent())
	require.False(t, missing.HasDiscoveredMaxConcurrent())
	require.False(t, missing.SetDiscoveredMaxConcurrent(3))
	require.True(t, missing.LastActivity().IsZero())
	missing.ClearDiscoveredMaxConcurrent()

	now := time.Now()
	limiter := NewChannelLimiter(Config{}, now)
	require.False(t, limiter.SetDiscoveredMaxConcurrent(0))
	require.True(t, limiter.SetDiscoveredMaxConcurrent(3))
	require.True(t, limiter.HasDiscoveredMaxConcurrent())
	require.False(t, limiter.SetDiscoveredMaxConcurrent(3))
	require.Equal(t, 3, limiter.GetMaxConcurrent())
	require.True(t, limiter.SetDiscoveredMaxConcurrent(-1))
	require.False(t, limiter.HasDiscoveredMaxConcurrent())
	require.Zero(t, limiter.GetMaxConcurrent())

	require.True(t, limiter.SetDiscoveredMaxConcurrent(4))
	limiter.UpdateConfig(Config{MaxConcurrent: 1})
	require.True(t, limiter.IsExplicitMaxConcurrent())
	require.False(t, limiter.SetDiscoveredMaxConcurrent(5))
	require.Equal(t, 1, limiter.GetMaxConcurrent())
	limiter.ClearDiscoveredMaxConcurrent()
	require.Equal(t, 1, limiter.GetMaxConcurrent())
	limiter.UpdateConfig(Config{})
	require.Zero(t, limiter.GetMaxConcurrent())
}

func TestRateLimitUtilizationReportsTheBusiestEnforcedDimension(t *testing.T) {
	require.Zero(t, (LimiterStatus{ActiveRequests: 2, WindowSize: 3}).Utilization())
	require.Equal(t, 0.75, (LimiterStatus{MaxRequests: 4, WindowSize: 3, MaxConcurrent: 4, ActiveRequests: 2}).Utilization())
	require.Equal(t, 0.8, (LimiterStatus{MaxRequests: 4, WindowSize: 3, MaxConcurrent: 5, ActiveRequests: 4}).Utilization())
}

func TestRateLimitReaperKeepsChannelAndCooldownState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := NewManager()
		defer manager.Stop()
		original := time.Now()
		channel := manager.GetOrCreateScoped("Chat", 2, "", Config{RPM: 4})
		stale := manager.GetOrCreateScoped("Chat", 2, "stale", Config{RPM: 2})
		cold := manager.GetOrCreateScoped("Chat", 2, "unused", Config{})
		cooling := manager.GetOrCreateScoped("Chat", 2, "cooling", Config{})
		channel.Status(original)
		stale.Status(original)
		manager.SetCooldownScoped("Chat", 2, "cooling", 72*time.Hour, original)
		require.Equal(t, original, stale.LastActivity())
		require.True(t, cold.LastActivity().IsZero())
		synctest.Wait()

		time.Sleep(49 * time.Hour)
		synctest.Wait()
		require.Nil(t, manager.GetScoped("Chat", 2, "stale"))
		require.Same(t, channel, manager.Get("Chat", 2))
		require.Same(t, cold, manager.GetScoped("Chat", 2, "unused"))
		require.Same(t, cooling, manager.GetScoped("Chat", 2, "cooling"))
		_, err := cooling.Acquire(t.Context(), 0, time.Now())
		require.ErrorIs(t, err, ErrInCooldown)

		time.Sleep(24 * time.Hour)
		synctest.Wait()
		require.Nil(t, manager.GetScoped("Chat", 2, "cooling"))
	})
}
