package autopilot

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSmartRouterUnrestrictedManagedRouteSubstitutesVetoedExactModel(t *testing.T) {
	cfg, modelStore := vetoTestConfig()
	cfg.Upstream[0].SupportedModels = nil
	exact, substitute := vetoExactProfile(), vetoSubstituteProfile()
	upsertProfiles(t, modelStore, exact, substitute)
	profileStore := newTestProfileStore(t)
	upsertBindingHealth(t, profileStore, HealthStateDead)
	manager, cleanup := createTestConfigManager(t, cfg)
	t.Cleanup(cleanup)
	router := NewSmartRouter(profileStore, nil, nil, manager)
	router.SetModelResolver(NewModelResolver(modelStore, manager))
	profile := vetoRequestProfile(exact.ModelID)
	upstream := manager.GetConfig().Upstream[0]
	require.Empty(t, upstream.SupportedModels)
	resolution := router.resolveChannelModel(profile, &upstream, nil)
	require.True(t, resolution.Supported)
	require.Equal(t, substitute.ModelID, resolution.ActualModel)
	require.Equal(t, substitute.ModelID, resolution.MappedModel)
	require.Equal(t, "auto_resolve", resolution.MappingSource)
	require.Contains(t, resolution.MappingReason, "exact_vetoed:")

	upstream.BaseURL, upstream.BaseURLs = "", nil
	resolution = router.resolveChannelModel(profile, &upstream, nil)
	require.True(t, resolution.Supported)
	require.Equal(t, exact.ModelID, resolution.ActualModel)
	require.Empty(t, resolution.MappedModel)
}

func TestSmartRouterRejectsSubstitutionForUnknownModelOnPinnedProtocol(t *testing.T) {
	cfg, modelStore := vetoTestConfig()
	upstream := cfg.Upstream[0]
	upstream.SupportedModels = nil
	profile := vetoSubstituteProfile()
	profile.ChannelKind = "images"
	upsertProfiles(t, modelStore, profile)
	manager, cleanup := createTestConfigManager(t, cfg)
	t.Cleanup(cleanup)
	router := NewSmartRouter(nil, nil, nil, manager)
	router.SetModelResolver(NewModelResolver(modelStore, manager))
	request := &RequestProfile{ChannelKind: "images", Model: "fixture-missing-model", EstTokens: 1}
	require.Empty(t, router.resolveChannelModels(request, &upstream, nil))
	require.False(t, router.resolveChannelModel(request, &upstream, nil).Supported)
}
