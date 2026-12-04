package autopilot

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNewAPISubscriptionWorkerRunsOnScheduleAndStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newTestSubscriptionStore(t)
		seedSubscription(t, store, &SubscriptionProfile{
			SubscriptionUID: "fixture-scheduled", Provider: "new_api",
			BaseURL: "https://fixture.invalid", AccessToken: sweepHealthyToken,
		})
		adapter := &subscriptionSweepAdapter{firstEntered: make(chan struct{}, 1), releaseFirst: make(chan struct{})}
		close(adapter.releaseFirst)
		service := NewNewApiSubscriptionSyncService(NewApiSubscriptionSyncServiceDeps{Store: store, Adapter: adapter})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		service.Start(ctx)
		defer service.Stop()

		time.Sleep(newApiSyncDefaultInterval - time.Nanosecond)
		synctest.Wait()
		require.Zero(t, adapter.calls.Load())
		require.Nil(t, store.Get("fixture-scheduled").LastBalanceRefreshAt)

		time.Sleep(time.Nanosecond)
		synctest.Wait()
		require.EqualValues(t, 1, adapter.calls.Load())
		profile := store.Get("fixture-scheduled")
		require.NotNil(t, profile.LastBalanceRefreshAt)
		require.EqualValues(t, 200, profile.Balance)
		require.Equal(t, []string{"new-model"}, profile.AvailableModels)

		service.Stop()
		time.Sleep(2 * newApiSyncDefaultInterval)
		require.EqualValues(t, 1, adapter.calls.Load())
		require.Equal(t, profile.LastBalanceRefreshAt, store.Get("fixture-scheduled").LastBalanceRefreshAt)
	})
}
