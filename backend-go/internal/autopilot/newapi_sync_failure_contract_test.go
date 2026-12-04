package autopilot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

type newAPIReadFailureAdapter struct {
	*catchUpFakeAdapter
	groupErr error
	modelErr error
}

func (a newAPIReadFailureAdapter) FetchGroups(ctx context.Context, url, token, user, mode string) (map[string]float64, error) {
	if a.groupErr != nil {
		return nil, a.groupErr
	}
	return a.catchUpFakeAdapter.FetchGroups(ctx, url, token, user, mode)
}

func (a newAPIReadFailureAdapter) FetchModels(ctx context.Context, url, token, user, mode string) ([]string, error) {
	if a.modelErr != nil {
		return nil, a.modelErr
	}
	return a.catchUpFakeAdapter.FetchModels(ctx, url, token, user, mode)
}

func TestNewAPISyncPreservesBalanceAndClassifiesGroupAndModelFailures(t *testing.T) {
	for _, tt := range []struct {
		name               string
		groupErr, modelErr error
		status             string
	}{
		{"rejected credentials during group lookup", errors.New("HTTP 403 from group service"), nil, newApiSyncStatusSyncError},
		{"temporary failure during model lookup", nil, errors.New("HTTP 503 from model catalog"), newApiSyncStatusStale},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fixture := &catchUpFakeAdapter{groups: map[string]float64{"default": 1}, models: []string{"replacement-model"}}
			svc, manager := newCatchUpFixture(t, fixture, false, nil)
			svc.adapter = newAPIReadFailureAdapter{catchUpFakeAdapter: fixture, groupErr: tt.groupErr, modelErr: tt.modelErr}
			const uid = "sub-catchup"
			now := time.Date(2026, time.October, 14, 12, 0, 0, 0, time.UTC)
			svc.now = func() time.Time { return now }
			knownRefresh := now.Add(-time.Hour)
			require.NoError(t, svc.store.Patch(uid, nil, func(p *SubscriptionProfile) error {
				p.Balance = 63
				p.AvailableModels = []string{"last-good-model"}
				p.LastBalanceRefreshAt = &knownRefresh
				return nil
			}))
			keys := manager.GetConfig().Upstream[0].APIKeyConfigs
			expired := now.Add(-time.Minute)
			keys[0].MultiplierSyncStatus = newApiSyncStatusFresh
			keys[0].MultiplierExpiresAt = &expired
			_, err := manager.UpdateUpstream(0, config.UpstreamUpdate{APIKeyConfigs: keys})
			require.NoError(t, err)

			result, err := svc.SyncNow(context.Background(), uid)
			wantErr := tt.groupErr
			if wantErr == nil {
				wantErr = tt.modelErr
			}
			require.ErrorIs(t, err, wantErr)
			require.False(t, result.Success)
			require.Equal(t, err.Error(), result.FailedReason)
			require.Len(t, result.Keys, 1)
			require.Equal(t, tt.status, result.Keys[0].SyncStatus)
			require.Equal(t, tt.status, manager.GetConfig().Upstream[0].APIKeyConfigs[0].MultiplierSyncStatus)
			stored := svc.store.Get(uid)
			require.Equal(t, float64(63), stored.Balance)
			require.Equal(t, []string{"last-good-model"}, stored.AvailableModels)
			require.True(t, stored.LastBalanceRefreshAt.Equal(knownRefresh))
			require.Equal(t, err.Error(), stored.LastBalanceRefreshError)
			require.Empty(t, fixture.provisionCalls)
		})
	}
}

type newAPIGroupRecoveryAdapter struct {
	*catchUpFakeAdapter
	failures map[string]error
	keys     map[string]string
}

func (a *newAPIGroupRecoveryAdapter) ProvisionKey(_ context.Context, _, _, _, _ string, opts NewApiProvisionOptions) (int, string, bool, string, error) {
	a.provisionCalls = append(a.provisionCalls, opts)
	a.nextTokenID++
	return a.nextTokenID, a.keys[opts.Group], false, opts.Name, a.failures[opts.Group]
}

func TestNewAPISyncCatchUpIgnoresUnavailableKeysAndBindsUsableGroups(t *testing.T) {
	fixture := &catchUpFakeAdapter{
		groups:      map[string]float64{"default": 1, "a-refused": 1, "b-masked": 1, "c-ready": 1},
		models:      []string{"catalog-model"},
		groupModels: map[string][]string{"a-refused": {"a-model"}, "b-masked": {"b-model"}, "c-ready": {"c-model"}},
		nextTokenID: 10,
	}
	svc, manager := newCatchUpFixture(t, fixture, true, nil)
	svc.adapter = &newAPIGroupRecoveryAdapter{
		catchUpFakeAdapter: fixture,
		failures:           map[string]error{"a-refused": errors.New("temporary upstream provisioning error")},
		keys:               map[string]string{"b-masked": "sk-abc***xyz", "c-ready": "sk-ready-group"},
	}
	result, err := svc.SyncNow(context.Background(), "sub-catchup")
	require.NoError(t, err)
	require.True(t, result.Success, "%+v", result)
	var attempted []string
	for _, req := range fixture.provisionCalls {
		attempted = append(attempted, req.Group)
	}
	require.Equal(t, []string{"a-refused", "b-masked", "c-ready"}, attempted)
	stored := svc.store.Get("sub-catchup")
	require.Len(t, stored.ProvisionedKeys, 2)
	require.Equal(t, "c-ready", stored.ProvisionedKeys[1].Group)
	require.Equal(t, StableKeyUID("sub-catchup", 13), stored.ProvisionedKeys[1].KeyUID)
	channel := manager.GetConfig().Upstream[0]
	require.ElementsMatch(t, []string{"sk-existing-default", "sk-ready-group"}, channel.APIKeys)
	require.Len(t, channel.APIKeyConfigs, 2)
	require.Equal(t, stored.ProvisionedKeys[1].KeyUID, channel.APIKeyConfigs[1].KeyUID)
}

func TestNewAPISyncCatchUpReportsConflictingRouteOwnership(t *testing.T) {
	fixture := &catchUpFakeAdapter{
		groups:      map[string]float64{"default": 1, "new-group": 1},
		models:      []string{"catalog-model"},
		groupModels: map[string][]string{"new-group": {"new-model"}},
		nextTokenID: 9,
	}
	svc, manager := newCatchUpFixture(t, fixture, true, nil)
	const foreignKey = "sk-foreign-owned-key"
	svc.adapter = &newAPIGroupRecoveryAdapter{catchUpFakeAdapter: fixture, keys: map[string]string{"new-group": foreignKey}}
	initial := manager.GetConfig().Upstream[0]
	keys := append(initial.APIKeyConfigs, config.APIKeyConfig{Key: foreignKey, SourceSubscriptionUID: "other-subscription", SourceRemoteTokenID: 91})
	_, err := manager.UpdateUpstream(0, config.UpstreamUpdate{APIKeys: append(initial.APIKeys, foreignKey), APIKeyConfigs: keys})
	require.NoError(t, err)
	before := manager.GetConfig().Upstream[0]

	result, err := svc.SyncNow(context.Background(), "sub-catchup")
	require.NoError(t, err)
	require.False(t, result.Success, "%+v", result)
	require.Contains(t, result.FailedReason, "ownership")
	require.Len(t, fixture.provisionCalls, 1)
	stored := svc.store.Get("sub-catchup")
	require.Len(t, stored.ProvisionedKeys, 2)
	require.Equal(t, "new-group", stored.ProvisionedKeys[1].Group)
	after := manager.GetConfig().Upstream[0]
	require.Equal(t, before.APIKeys, after.APIKeys)
	require.Equal(t, before.APIKeyConfigs[1], after.APIKeyConfigs[1])
}
