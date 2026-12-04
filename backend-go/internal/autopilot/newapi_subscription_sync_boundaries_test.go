package autopilot

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestNewAPISyncRejectsUnknownAndMisconfiguredSubscriptions(t *testing.T) {
	store := newTestSubscriptionStore(t)
	seedSubscription(t, store, &SubscriptionProfile{SubscriptionUID: "fixture-other", Provider: "other"})
	seedSubscription(t, store, &SubscriptionProfile{SubscriptionUID: "fixture-no-url", Provider: "new_api", BaseURL: "  "})
	adapter := &subscriptionSweepAdapter{}
	service := NewNewApiSubscriptionSyncService(NewApiSubscriptionSyncServiceDeps{Store: store, Adapter: adapter})
	for _, test := range []struct{ uid, wantUID, detail string }{
		{"  ", "", "subscriptionUID"},
		{" fixture-missing ", "fixture-missing", "fixture-missing"},
		{"fixture-other", "fixture-other", "provider=other"},
		{"fixture-no-url", "fixture-no-url", "baseUrl"},
	} {
		result, err := service.SyncNow(t.Context(), test.uid)
		require.ErrorContains(t, err, test.detail)
		require.Equal(t, test.wantUID, result.SubscriptionUID)
		require.Empty(t, result.Keys)
		require.False(t, result.Success)
	}
	require.Zero(t, adapter.calls.Load())
}

func TestNewAPISyncAllAsyncRefreshesOnlyNewAPISubscriptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newTestSubscriptionStore(t)
		for _, test := range []struct{ uid, provider string }{{"fixture-newapi", "new_api"}, {"fixture-other", "other"}} {
			seedSubscription(t, store, &SubscriptionProfile{
				SubscriptionUID: test.uid, Provider: test.provider, BaseURL: "https://fixture.invalid", AccessToken: sweepHealthyToken,
			})
		}
		adapter := &subscriptionSweepAdapter{firstEntered: make(chan struct{}, 1), releaseFirst: make(chan struct{})}
		close(adapter.releaseFirst)
		service := NewNewApiSubscriptionSyncService(NewApiSubscriptionSyncServiceDeps{Store: store, Adapter: adapter})
		service.SyncAllNewAPIAsync(t.Context())
		synctest.Wait()
		require.EqualValues(t, 1, adapter.calls.Load())
		newAPI := store.Get("fixture-newapi")
		require.NotNil(t, newAPI.LastBalanceRefreshAt)
		require.EqualValues(t, 200, newAPI.Balance)
		require.Equal(t, []string{"new-model"}, newAPI.AvailableModels)
		require.Nil(t, store.Get("fixture-other").LastBalanceRefreshAt)
	})
}

type fixtureNewAPIAccountGroups struct {
	*catchUpFakeAdapter
}

func (a fixtureNewAPIAccountGroups) FetchGroups(ctx context.Context, baseURL, token, user, mode string) (map[string]float64, error) {
	if token == "fixture-failed-account" {
		return nil, errors.New("fixture group catalog unavailable")
	}
	return a.catchUpFakeAdapter.FetchGroups(ctx, baseURL, token, user, mode)
}

func TestNewAPISyncIsolatesAccountGroupFailureFromPrimaryAndSibling(t *testing.T) {
	const uid = "sub-catchup"
	fixture := &catchUpFakeAdapter{groups: map[string]float64{"default": 1}, models: []string{"catalog-model"}}
	service, manager := newCatchUpFixture(t, fixture, false, nil)
	service.adapter = fixtureNewAPIAccountGroups{catchUpFakeAdapter: fixture}
	now := time.Date(2026, time.December, 4, 12, 0, 0, 0, time.UTC)
	service.now = func() time.Time { return now }
	require.NoError(t, service.store.Patch(uid, nil, func(p *SubscriptionProfile) error {
		p.Accounts = []NewApiAccount{
			{AccountUID: "fixture-failed", AccessToken: "fixture-failed-account", ProvisionedKeys: []NewApiProvisionedKey{{TokenID: 7, Group: "default"}}},
			{AccountUID: "fixture-healthy", AccessToken: "fixture-healthy-account", ProvisionedKeys: []NewApiProvisionedKey{{TokenID: 8, Group: "default"}}},
		}
		return nil
	}))
	upstream := manager.GetConfig().Upstream[0]
	upstream.APIKeyConfigs = append(upstream.APIKeyConfigs,
		config.APIKeyConfig{Key: "fixture-unavailable-key", SourceSubscriptionUID: uid, SourceRemoteTokenID: 7},
		config.APIKeyConfig{Key: "fixture-available-key", SourceSubscriptionUID: uid, SourceRemoteTokenID: 8},
	)
	upstream.APIKeys = append(upstream.APIKeys, "fixture-unavailable-key", "fixture-available-key")
	_, err := manager.UpdateUpstream(0, config.UpstreamUpdate{APIKeys: upstream.APIKeys, APIKeyConfigs: upstream.APIKeyConfigs})
	require.NoError(t, err)
	result, err := service.SyncNow(t.Context(), uid)
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Len(t, result.Keys, 3)
	state := map[int64]string{1: newApiSyncStatusFresh, 7: newApiSyncStatusSyncError, 8: newApiSyncStatusFresh}
	for _, key := range result.Keys {
		require.Equal(t, state[key.SourceRemoteTokenID], key.SyncStatus)
	}
	channelKeys := manager.GetConfig().Upstream[0].APIKeyConfigs
	require.Len(t, channelKeys, 3)
	for _, key := range channelKeys {
		require.Equal(t, state[key.SourceRemoteTokenID], key.MultiplierSyncStatus)
	}
	profile := service.store.Get(uid)
	require.EqualValues(t, 100, profile.Balance)
	require.Equal(t, "error", profile.Accounts[0].Status)
	require.Contains(t, profile.Accounts[0].LastSyncError, "fixture group catalog unavailable")
	require.Equal(t, "active", profile.Accounts[1].Status)
	require.Empty(t, profile.Accounts[1].LastSyncError)
	require.Equal(t, StableKeyUID(uid, 8), profile.Accounts[1].ProvisionedKeys[0].KeyUID)
	require.ErrorContains(t, service.ReconcileAccountProvisioned(profile, "fixture-missing-account", nil, nil), "fixture-missing-account")
}

func TestNewAPIAccountHealingPrunesDeletedTokensOnlyForTheirOwner(t *testing.T) {
	const uid, target, owner = "newapi-ch-1", "fixture-target", "fixture-account"
	store := newTestSubscriptionStore(t)
	profile := &SubscriptionProfile{
		SubscriptionUID:   uid,
		LinkedChannelUIDs: []string{target},
		ProvisionedKeys:   []NewApiProvisionedKey{{TokenID: 5, Group: "default"}},
		Accounts: []NewApiAccount{
			{AccountUID: owner, ProvisionedKeys: []NewApiProvisionedKey{{TokenID: 11, Group: "default"}, {TokenID: 12, Group: "default"}, {TokenID: 99, Group: "default"}}},
			{AccountUID: "fixture-other", ProvisionedKeys: []NewApiProvisionedKey{{TokenID: 20, Group: "default"}}},
		},
	}
	seedSubscription(t, store, profile)
	keys := []string{"fixture-primary", "fixture-healthy", "fixture-deleted", "fixture-other"}
	var configs []config.APIKeyConfig
	for i, token := range []int64{5, 11, 99, 20} {
		configs = append(configs, config.APIKeyConfig{Key: keys[i], KeyUID: StableKeyUID(uid, token), SourceSubscriptionUID: uid, SourceRemoteTokenID: token})
	}
	service := healService(t, healChannel(target, keys, configs))
	service.store = store
	adapter := &healFakeAdapter{
		tokens: []NewApiToken{{ID: 11, Key: "fixture-healthy"}, {ID: 12, Key: "sk-mask***key"}},
		revealErrID: map[int]error{
			12: errors.New("fixture token detail unavailable"),
		},
	}
	desired := []newApiDesiredKey{healDesired(11, "default"), healDesired(12, "default"), healDesired(99, "default")}
	service.healMissingProvisionedKeys(t.Context(), profile, adapter, "https://fixture.invalid", "fixture-credential", "1", NewApiAuthModeBearer, desired, owner)
	require.Equal(t, 1, adapter.listCalls)
	require.ElementsMatch(t, []string{"fixture-primary", "fixture-healthy", "fixture-other"}, service.cfgManager.GetConfig().Upstream[0].APIKeys)
	updated := store.Get(uid)
	require.Equal(t, profile.ProvisionedKeys, updated.ProvisionedKeys)
	require.Equal(t, profile.Accounts[0].ProvisionedKeys[:2], updated.Accounts[0].ProvisionedKeys)
	require.Equal(t, profile.Accounts[1].ProvisionedKeys, updated.Accounts[1].ProvisionedKeys)
}
