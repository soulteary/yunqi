package autopilot

import (
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestManagerReportsExactAndEquivalentProfileSourcesForPinnedModels(t *testing.T) {
	const kind = "chat"
	const exact = "deepseek-v4-flash"
	cfg := modelPreviewConfig("auto")
	cfg.Upstream[0].SupportedModels = nil
	manager, cleanup := createTestConfigManager(t, cfg)
	t.Cleanup(cleanup)
	upstream := manager.GetConfig().Upstream[0]
	profile := routingPolicyProfile(kind, exact, ModelFamilyDeepSeek)
	profile.ChannelUID = upstream.ChannelUID
	resolver := NewModelResolver(newModelPreviewStore(t, profile), manager)
	autopilot := &Manager{cfgManager: manager, modelResolver: resolver}

	for _, test := range []struct{ requested, source, reason string }{
		{exact, "model_profile_exact", "found_exact_model_in_profile"},
		{"deepseek-chat", "model_profile_equivalent", "found_equivalent_model_in_profile"},
	} {
		supported, actual, source, reason := autopilot.ResolveModelSupportWithFloor(kind, &upstream, test.requested, CapabilityFloor{})
		require.True(t, supported)
		require.Equal(t, exact, actual)
		require.Equal(t, test.source, source)
		require.Equal(t, test.reason, reason)
	}
	supported, _, source, _ := autopilot.ResolveModelSupport(kind, nil, exact)
	require.False(t, supported)
	require.Equal(t, "invalid_input", source)

	upstream.SupportedModels = []string{exact}
	withoutProfiles := &Manager{cfgManager: manager}
	for _, test := range []struct {
		model   string
		allowed bool
	}{{exact, true}, {"fixture-unsupported-model", false}} {
		supported, actual, source, _ := withoutProfiles.ResolveModelSupport(kind, &upstream, test.model)
		require.Equal(t, test.allowed, supported)
		require.Empty(t, actual)
		require.Equal(t, "explain", source)
	}
	unsupported := config.UpstreamConfig{ChannelUID: "fixture-empty", SupportedModels: []string{"another-fixture"}}
	supported, actual, source, _ := autopilot.ResolveModelSupport(kind, &unsupported, exact)
	require.False(t, supported)
	require.Empty(t, actual)
	require.Equal(t, "explain", source)
}
