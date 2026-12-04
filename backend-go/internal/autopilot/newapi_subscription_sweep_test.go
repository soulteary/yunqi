package autopilot

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

const (
	sweepHealthyToken = "fixture-sweep-healthy"
	sweepFailingToken = "fixture-sweep-failing"
)

type subscriptionSweepAdapter struct {
	subscriptionRenewalAdapter
	firstEntered chan struct{}
	releaseFirst chan struct{}
	calls        atomic.Int64
}

func (a *subscriptionSweepAdapter) VerifyWithFallback(ctx context.Context, baseURL, token, userID, mode string) (*NewApiUserSelf, string, error) {
	a.calls.Add(1)
	switch token {
	case sweepHealthyToken:
		select {
		case a.firstEntered <- struct{}{}:
		default:
		}
		select {
		case <-a.releaseFirst:
			return a.subscriptionRenewalAdapter.VerifyWithFallback(ctx, baseURL, token, userID, mode)
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	case sweepFailingToken:
		return nil, "", errors.New("fixture upstream inaccessible")
	default:
		return nil, "", errors.New("unexpected provider credential")
	}
}

func TestNewAPISubscriptionSweepSkipsOverlapAndIsolatesErrors(t *testing.T) {
	store, err := NewSubscriptionStoreWithDB(newTestDB(t))
	require.NoError(t, err)
	const endpoint = "https://subscription.example.test"
	for _, profile := range []*SubscriptionProfile{
		{SubscriptionUID: "healthy", Provider: "new_api", AccessToken: sweepHealthyToken, BaseURL: endpoint},
		{SubscriptionUID: "failing", Provider: "new_api", AccessToken: sweepFailingToken, BaseURL: endpoint, Balance: 73},
		{SubscriptionUID: "foreign", Provider: "openai", AccessToken: "fixture-other-provider", BaseURL: endpoint, Balance: 51},
	} {
		require.NoError(t, store.Create(profile))
	}
	adapter := &subscriptionSweepAdapter{firstEntered: make(chan struct{}, 1), releaseFirst: make(chan struct{})}
	now := time.Date(2026, time.May, 13, 6, 0, 0, 0, time.UTC)
	var enabled bool
	service := NewNewApiSubscriptionSyncService(NewApiSubscriptionSyncServiceDeps{
		Store: store, Adapter: adapter, PerUIDTimeout: 15 * time.Second,
		Now: func() time.Time { return now }, Enabled: func() bool { return enabled },
	})
	service.SweepAll(context.Background())
	require.Zero(t, adapter.calls.Load())
	enabled = true

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		service.SweepAll(ctx)
	}()
	t.Cleanup(func() { cancel(); <-finished })
	waitForSubscriptionSweep(t, ctx, adapter.firstEntered)

	overlapDone := make(chan struct{})
	go func() {
		defer close(overlapDone)
		service.SweepAll(ctx)
	}()
	t.Cleanup(func() { cancel(); <-overlapDone })
	waitForSubscriptionSweep(t, ctx, overlapDone)
	close(adapter.releaseFirst)
	waitForSubscriptionSweep(t, ctx, finished)
	require.Equal(t, int64(2), adapter.calls.Load())

	healthy := store.Get("healthy")
	require.NotNil(t, healthy)
	require.EqualValues(t, 200, healthy.Balance)
	require.Equal(t, []string{"new-model"}, healthy.AvailableModels)
	require.Equal(t, &now, healthy.LastBalanceRefreshAt)
	failing := store.Get("failing")
	require.NotNil(t, failing)
	require.EqualValues(t, 73, failing.Balance)
	require.Contains(t, failing.LastBalanceRefreshError, "fixture upstream inaccessible")
	foreign := store.Get("foreign")
	require.NotNil(t, foreign)
	require.EqualValues(t, 51, foreign.Balance)
	require.Nil(t, foreign.LastBalanceRefreshAt)
}

func waitForSubscriptionSweep(t *testing.T, ctx context.Context, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-ctx.Done():
		t.Fatalf("waiting for subscription sweep: %v", ctx.Err())
	}
}

const affectedAccountToken = "fixture-affected-account"

type subscriptionAccountFailureAdapter struct {
	subscriptionRenewalAdapter
	failure string
}

func (a *subscriptionAccountFailureAdapter) VerifyWithFallback(ctx context.Context, baseURL, token, userID, mode string) (*NewApiUserSelf, string, error) {
	if token == affectedAccountToken && a.failure == "unauthorized" {
		return nil, "", errors.New("fixture unauthorized account")
	}
	return a.subscriptionRenewalAdapter.VerifyWithFallback(ctx, baseURL, token, userID, mode)
}

func (a *subscriptionAccountFailureAdapter) FetchGroups(ctx context.Context, baseURL, token, userID, mode string) (map[string]float64, error) {
	if token == affectedAccountToken && a.failure == "invalid group ratio" {
		return map[string]float64{"default": -1}, nil
	}
	return a.subscriptionRenewalAdapter.FetchGroups(ctx, baseURL, token, userID, mode)
}

func TestNewAPISubscriptionAccountFailureIsolatesAndRecoversOwnedKeys(t *testing.T) {
	for _, failure := range []string{"unauthorized", "invalid group ratio"} {
		t.Run(failure, func(t *testing.T) {
			const uid, channelUID = "sub-account-sync", "ch-account-sync"
			const endpoint = "https://subscription.example.test"
			const affectedKey, healthyKey, foreignKey = "fixture-affected-key", "fixture-healthy-key", "fixture-foreign-key"
			manager := newProxyTestConfigManager(t, config.UpstreamConfig{
				ChannelUID: channelUID, Name: "fixture channel", BaseURL: endpoint, ServiceType: "claude",
				APIKeys: []string{affectedKey, healthyKey, foreignKey},
				APIKeyConfigs: []config.APIKeyConfig{
					{Key: affectedKey, SourceSubscriptionUID: uid, SourceRemoteTokenID: 11, MultiplierSyncStatus: newApiSyncStatusFresh},
					{Key: healthyKey, SourceSubscriptionUID: uid, SourceRemoteTokenID: 22, MultiplierSyncStatus: newApiSyncStatusFresh},
					{Key: foreignKey, SourceSubscriptionUID: "other", SourceRemoteTokenID: 33, MultiplierSyncStatus: newApiSyncStatusFresh},
				},
			})
			manager.CloseWatcher()
			store, err := NewSubscriptionStoreWithDB(newTestDB(t))
			require.NoError(t, err)
			require.NoError(t, store.Create(&SubscriptionProfile{
				SubscriptionUID: uid, Provider: "new_api", BaseURL: endpoint, LinkedChannelUIDs: []string{channelUID, "removed-channel"},
				Accounts: []NewApiAccount{
					{AccountUID: "affected", AccessToken: affectedAccountToken, Balance: 50, Status: "active",
						ProvisionedKeys: []NewApiProvisionedKey{{Name: "affected", Group: "default", TokenID: 11}}},
					{AccountUID: "healthy", AccessToken: "fixture-healthy-account", Status: "active",
						ProvisionedKeys: []NewApiProvisionedKey{{Name: "healthy", Group: "default", TokenID: 22}}},
				},
			}))
			now := time.Date(2026, time.May, 13, 6, 0, 0, 0, time.UTC)
			adapter := &subscriptionAccountFailureAdapter{
				failure:                    failure,
				subscriptionRenewalAdapter: subscriptionRenewalAdapter{groups: map[string]float64{"default": 1.25}},
			}
			service := NewNewApiSubscriptionSyncService(NewApiSubscriptionSyncServiceDeps{
				Store: store, CfgManager: manager, Adapter: adapter, QuietLogs: true, Now: func() time.Time { return now },
			})
			first, err := service.SyncNow(context.Background(), " "+uid+" ")
			require.NoError(t, err)
			require.Equal(t, uid, first.SubscriptionUID)
			require.Len(t, first.Keys, 2)
			require.Equal(t, newApiSyncStatusSyncError, first.Keys[0].SyncStatus)
			require.Equal(t, newApiSyncStatusFresh, first.Keys[1].SyncStatus)
			profile := store.Get(uid)
			require.Equal(t, "error", profile.Accounts[0].Status)
			require.EqualValues(t, 50, profile.Accounts[0].Balance)
			require.Equal(t, now, profile.Accounts[0].LastCheckedAt)
			require.NotEmpty(t, profile.Accounts[0].LastSyncError)
			require.Equal(t, "active", profile.Accounts[1].Status)
			require.EqualValues(t, 200, profile.Accounts[1].Balance)
			keys := manager.GetConfig().Upstream[0].APIKeyConfigs
			require.Len(t, keys, 3)
			require.Equal(t, newApiSyncStatusSyncError, keys[0].MultiplierSyncStatus)
			require.Equal(t, newApiSyncStatusFresh, keys[1].MultiplierSyncStatus)
			require.Equal(t, newApiSyncStatusFresh, keys[2].MultiplierSyncStatus)
			require.Empty(t, keys[2].MultiplierSyncError)

			adapter.failure = ""
			second, err := service.SyncNow(context.Background(), uid)
			require.NoError(t, err)
			require.Len(t, second.Keys, 2)
			require.Equal(t, newApiSyncStatusFresh, second.Keys[0].SyncStatus)
			profile = store.Get(uid)
			require.Equal(t, "active", profile.Accounts[0].Status)
			require.Empty(t, profile.Accounts[0].LastSyncError)
			require.EqualValues(t, 200, profile.Accounts[0].Balance)
			keys = manager.GetConfig().Upstream[0].APIKeyConfigs
			require.Equal(t, newApiSyncStatusFresh, keys[0].MultiplierSyncStatus)
			require.Empty(t, keys[0].MultiplierSyncError)
			require.NotNil(t, keys[0].GroupMultiplier)
			require.Equal(t, 1.25, *keys[0].GroupMultiplier)
		})
	}
}
