package autopilot

import (
	"context"
	"errors"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestNewAPISyncRejectsConflictingBindingsWithoutOverwritingOwnership(t *testing.T) {
	for _, tt := range []struct {
		name, owner string
		tokenID     int64
	}{
		{"foreign ownership", "another-subscription", 1},
		{"different remote identity", "sub-catchup", 9},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const uid = "sub-catchup"
			fixture := &catchUpFakeAdapter{groups: map[string]float64{"default": 1}, models: []string{"catalog-model"}}
			svc, manager := newCatchUpFixture(t, fixture, false, nil)
			require.NoError(t, svc.store.LinkChannel(uid, "retired-channel"))
			keys := manager.GetConfig().Upstream[0].APIKeyConfigs
			keys[0].SourceSubscriptionUID = tt.owner
			keys[0].SourceRemoteTokenID = tt.tokenID
			keys[0].KeyUID = StableKeyUID(uid, 1)
			_, err := manager.UpdateUpstream(0, config.UpstreamUpdate{APIKeyConfigs: keys, SkipAPIKeyConfigMerge: true})
			require.NoError(t, err)
			existing := manager.GetConfig().Upstream[0].APIKeyConfigs[0]
			require.Equal(t, tt.owner, existing.SourceSubscriptionUID)
			require.Equal(t, tt.tokenID, existing.SourceRemoteTokenID)

			result, err := svc.SyncNow(context.Background(), uid)
			require.ErrorContains(t, err, "ownership")
			require.False(t, result.Success)
			require.Len(t, result.Keys, 1)
			require.Equal(t, newApiSyncStatusRelinkRequired, result.Keys[0].SyncStatus)
			require.Equal(t, result.FailedReason, svc.store.Get(uid).LastBalanceRefreshError)
			binding := manager.GetConfig().Upstream[0].APIKeyConfigs[0]
			require.Equal(t, existing.Key, binding.Key)
			require.Equal(t, existing.SourceSubscriptionUID, binding.SourceSubscriptionUID)
			require.Equal(t, existing.SourceRemoteTokenID, binding.SourceRemoteTokenID)
			if tt.owner != uid {
				require.Equal(t, existing, binding)
			}
		})
	}
}

func TestNewAPISyncRetainsLastKnownMultiplierForMissingRemoteGroup(t *testing.T) {
	fixture := &catchUpFakeAdapter{groups: map[string]float64{"new-group": 1}, models: []string{"catalog-model"}}
	svc, manager := newCatchUpFixture(t, fixture, false, nil)
	result, err := svc.SyncNow(context.Background(), "sub-catchup")
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Len(t, result.Keys, 1)
	require.Equal(t, newApiSyncStatusRemoteMissing, result.Keys[0].SyncStatus)
	require.Equal(t, float64(1), result.Keys[0].GroupMultiplier)
	require.Empty(t, result.Keys[0].MultiplierExpiresAt)
	channel := manager.GetConfig().Upstream[0]
	require.Equal(t, []string{"sk-existing-default"}, channel.APIKeys)
	require.Len(t, channel.APIKeyConfigs, 1)
	binding := channel.APIKeyConfigs[0]
	require.Equal(t, newApiSyncStatusRemoteMissing, binding.MultiplierSyncStatus)
	require.Nil(t, binding.MultiplierExpiresAt)
	require.NotNil(t, binding.GroupMultiplier)
	require.Equal(t, float64(1), *binding.GroupMultiplier)
}

type newAPIInterruptedTokenListing struct {
	*catchUpFakeAdapter
	pages []int
}

func (a *newAPIInterruptedTokenListing) ListTokens(_ context.Context, _, _, _, _ string, page, size int) ([]NewApiToken, error) {
	a.pages = append(a.pages, page)
	if page > 1 {
		return nil, errors.New("fixture: second token page unavailable")
	}
	tokens := make([]NewApiToken, size)
	for i := range tokens {
		tokens[i].ID = i + 2
	}
	return tokens, nil
}

func (a *newAPIInterruptedTokenListing) GetTokenKey(context.Context, string, string, string, string, int) (string, error) {
	return "", errors.New("fixture: no key should need revealing")
}

func TestNewAPISyncDoesNotPruneKeysWhenTokenListingIsIncomplete(t *testing.T) {
	fixture := &catchUpFakeAdapter{groups: map[string]float64{"default": 1}, models: []string{"catalog-model"}}
	svc, manager := newCatchUpFixture(t, fixture, false, nil)
	adapter := &newAPIInterruptedTokenListing{catchUpFakeAdapter: fixture}
	svc.adapter = adapter
	result, err := svc.SyncNow(context.Background(), "sub-catchup")
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, []int{1, 2}, adapter.pages)
	require.Equal(t, []string{"sk-existing-default"}, manager.GetConfig().Upstream[0].APIKeys)
	persisted := svc.store.Get("sub-catchup")
	require.Len(t, persisted.ProvisionedKeys, 1)
	require.Equal(t, 1, persisted.ProvisionedKeys[0].TokenID)
}
