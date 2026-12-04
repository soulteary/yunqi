package autopilot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

type subscriptionRenewalAdapter struct {
	verifyError error
	groups      map[string]float64
}

func (adapter *subscriptionRenewalAdapter) VerifyWithFallback(context.Context, string, string, string, string) (*NewApiUserSelf, string, error) {
	if adapter.verifyError != nil {
		return nil, "", adapter.verifyError
	}
	return &NewApiUserSelf{ID: 42, Username: "test-account", Quota: 200, UsedQuota: 40}, "42", nil
}

func (adapter *subscriptionRenewalAdapter) FetchGroups(context.Context, string, string, string, string) (map[string]float64, error) {
	return adapter.groups, nil
}

func (*subscriptionRenewalAdapter) FetchModels(context.Context, string, string, string, string) ([]string, error) {
	return []string{"new-model"}, nil
}

const renewalSubscriptionUID = "sub-renewal"

func newSubscriptionRenewalFixture(t *testing.T, adapter NewApiSyncAdapter) (*NewApiSubscriptionSyncService, *config.ConfigManager, time.Time) {
	t.Helper()
	now := time.Date(2026, time.May, 10, 1, 0, 0, 0, time.UTC)
	expired, valid := now.Add(-time.Minute), now.Add(time.Minute)
	store, err := NewSubscriptionStoreWithDB(newTestDB(t))
	require.NoError(t, err)
	const channelUID = "ch-renewal"
	const endpoint = "https://catalog.example.test"
	const first = "test-owned-key-a"
	const second = "test-owned-key-b"
	const foreign = "test-foreign-key"
	manager := newProxyTestConfigManager(t, config.UpstreamConfig{
		ChannelUID:         channelUID,
		BaseURL:            endpoint,
		ServiceType:        "claude",
		MaxGroupMultiplier: floatPtr(2),
		APIKeys:            []string{first, second, foreign},
		APIKeyConfigs: []config.APIKeyConfig{
			{Key: first, SourceSubscriptionUID: renewalSubscriptionUID, SourceRemoteTokenID: 1, MultiplierSyncStatus: newApiSyncStatusFresh, MultiplierExpiresAt: &expired},
			{Key: second, SourceSubscriptionUID: renewalSubscriptionUID, SourceRemoteTokenID: 2, MultiplierSyncStatus: newApiSyncStatusFresh, MultiplierExpiresAt: &valid},
			{Key: foreign, SourceSubscriptionUID: "other-subscription", SourceRemoteTokenID: 3, MultiplierSyncStatus: newApiSyncStatusFresh, MultiplierExpiresAt: &expired},
		},
	})
	require.NoError(t, store.Create(&SubscriptionProfile{
		SubscriptionUID: renewalSubscriptionUID, Provider: "new_api", BaseURL: endpoint,
		AccessToken: "test-access-token", Balance: 100, AvailableModels: []string{"old-model"},
		LinkedChannelUIDs: []string{channelUID},
		ProvisionedKeys: []NewApiProvisionedKey{
			{Name: "standard", Group: "standard", TokenID: 1, GroupMultiplier: 1},
			{Name: "premium", Group: "premium", TokenID: 2, GroupMultiplier: 1.5},
		},
	}))
	service := NewNewApiSubscriptionSyncService(NewApiSubscriptionSyncServiceDeps{
		Store: store, CfgManager: manager, Adapter: adapter, QuietLogs: true,
		Now: func() time.Time { return now },
	})
	return service, manager, now
}

func TestSubscriptionRenewalPreservesUnexpiredAndForeignKeys(t *testing.T) {
	for _, tt := range []struct {
		name, verifyError       string
		groups                  map[string]float64
		first, second, reported string
		wantMessage             string
	}{
		{
			name: "transient outage", verifyError: "temporary upstream failure",
			first: newApiSyncStatusStale, second: newApiSyncStatusFresh, reported: newApiSyncStatusStale,
			wantMessage: "temporary upstream failure",
		},
		{
			name: "authorization rejected", verifyError: "upstream returned 403",
			first: newApiSyncStatusSyncError, second: newApiSyncStatusSyncError, reported: newApiSyncStatusSyncError,
			wantMessage: "upstream returned 403",
		},
		{
			name: "invalid multiplier", groups: map[string]float64{"standard": -1},
			first: newApiSyncStatusSyncError, second: newApiSyncStatusSyncError, reported: newApiSyncStatusSyncError,
			wantMessage: "standard",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			adapter := &subscriptionRenewalAdapter{groups: tt.groups}
			if tt.verifyError != "" {
				adapter.verifyError = errors.New(tt.verifyError)
			}
			service, manager, _ := newSubscriptionRenewalFixture(t, adapter)
			result, err := service.SyncNow(context.Background(), renewalSubscriptionUID)
			require.ErrorContains(t, err, tt.wantMessage)
			require.False(t, result.Success)
			require.Equal(t, err.Error(), result.FailedReason)
			require.Len(t, result.Keys, 2)
			require.Equal(t, tt.reported, result.Keys[0].SyncStatus)
			require.Equal(t, tt.reported, result.Keys[1].SyncStatus)
			profile := service.store.Get(renewalSubscriptionUID)
			require.Equal(t, result.FailedReason, profile.LastBalanceRefreshError)
			require.EqualValues(t, 100, profile.Balance)
			require.Equal(t, []string{"old-model"}, profile.AvailableModels)

			keys := manager.GetConfig().Upstream[0].APIKeyConfigs
			require.Len(t, keys, 3)
			require.Equal(t, tt.first, keys[0].MultiplierSyncStatus)
			require.Equal(t, tt.second, keys[1].MultiplierSyncStatus)
			require.Equal(t, newApiSyncStatusFresh, keys[2].MultiplierSyncStatus)
			require.Empty(t, keys[2].MultiplierSyncError)
		})
	}
}

func TestSubscriptionRenewalUpdatesEligibleKeysAndRejectsOverLimit(t *testing.T) {
	adapter := &subscriptionRenewalAdapter{groups: map[string]float64{"standard": 1.25, "premium": 3}}
	service, manager, now := newSubscriptionRenewalFixture(t, adapter)
	result, err := service.SyncNow(context.Background(), renewalSubscriptionUID)
	require.NoError(t, err)
	require.False(t, result.Success)
	require.True(t, result.ModelsHashChanged)
	require.Len(t, result.Keys, 2)
	require.Equal(t, newApiSyncStatusFresh, result.Keys[0].SyncStatus)
	require.Equal(t, newApiSyncStatusOverLimit, result.Keys[1].SyncStatus)
	require.Equal(t, now.Add(newApiSyncTTL).Format(time.RFC3339), result.Keys[0].MultiplierExpiresAt)
	require.Empty(t, result.Keys[1].MultiplierExpiresAt)
	profile := service.store.Get(renewalSubscriptionUID)
	require.Equal(t, []string{"new-model"}, profile.AvailableModels)
	require.EqualValues(t, 200, profile.Balance)
	require.EqualValues(t, 40, profile.UsedQuota)
	require.Equal(t, "test-account", profile.Username)
	require.Equal(t, "42", profile.UserID)
	require.Equal(t, &now, profile.LastBalanceRefreshAt)

	keys := manager.GetConfig().Upstream[0].APIKeyConfigs
	require.Equal(t, newApiSyncStatusFresh, keys[0].MultiplierSyncStatus)
	require.Equal(t, 1.25, *keys[0].GroupMultiplier)
	require.Equal(t, newApiSyncStatusOverLimit, keys[1].MultiplierSyncStatus)
	require.Nil(t, keys[1].MultiplierExpiresAt)
	require.Equal(t, newApiSyncStatusFresh, keys[2].MultiplierSyncStatus)
}
