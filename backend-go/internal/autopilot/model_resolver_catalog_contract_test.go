package autopilot

import (
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestModelResolverCatalogExcludesUnapprovedAndFailedProfiles(t *testing.T) {
	const channel, approved, unapproved = "ch-resolver-reviewed", "provider/reviewed", "provider/pending"
	cfg := config.Config{
		Upstream: []config.UpstreamConfig{{
			ChannelUID: channel, ServiceType: "claude", BaseURL: "https://reviewed-catalog.invalid", APIKeys: []string{"fixture-catalog-key"},
			ModelImport: &config.ModelImportState{
				Policy:   config.ModelImportPolicy{Enabled: true},
				Approved: []config.ImportedModel{{ID: "reviewed", UpstreamID: approved}},
			},
		}},
		AutopilotRouting: config.DefaultAutopilotRoutingConfig(),
	}
	profiles := []ModelProfile{
		makeModelProfile(approved, ModelFamilyClaude, QualityTierHigh, 128_000, false, false, true, true, 20),
		makeModelProfile(unapproved, ModelFamilyClaude, QualityTierPremium, 256_000, true, true, true, true, 10),
		makeModelProfile("provider/failed", ModelFamilyClaude, QualityTierPremium, 256_000, true, true, true, false, 10),
	}
	for i := range profiles {
		profiles[i].ChannelUID = channel
	}
	resolver := newTestResolverWithConfig(t, profiles, cfg)
	floor := CapabilityFloor{MinContextTokens: 64_000, NeedsToolCalls: true}
	target, found, reason := resolver.ResolveModel(unapproved, channel, "messages", "metrics_test", floor)
	require.True(t, found, reason)
	require.Equal(t, approved, target.Model)
	target, found, reason = resolver.ResolveModelAnyEndpointWithFloor(unapproved, channel, "messages", floor)
	require.True(t, found, reason)
	require.Equal(t, approved, target.Model)
	all := resolver.ResolveModelsAnyEndpointWithFloor(unapproved, channel, "messages", floor, 0)
	require.Len(t, all, 1)
	require.Equal(t, approved, all[0].profile.ModelID)
	require.Empty(t, resolver.ResolveModelsAnyEndpointWithFloor(unapproved, channel, "messages", CapabilityFloor{NeedsVision: true}, 0))
}

func TestModelResolverDisabledCapabilityFloorStillRequiresAProbedEndpoint(t *testing.T) {
	const model = "fixture-exact-probe"
	cfg := config.Config{AutopilotRouting: config.DefaultAutopilotRoutingConfig()}
	cfg.AutopilotRouting.ModelMapping.CapabilityFloorEnabled = false
	for _, tt := range []struct {
		name   string
		probed bool
		reason string
	}{
		{"failed probe", false, "no_probed_model"},
		{"verified endpoint", true, "found_exact_model_in_profile"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			profile := makeModelProfile(model, ModelFamilyClaude, QualityTierHigh, 16_000, false, false, false, tt.probed, 20)
			resolver := newTestResolverWithConfig(t, []ModelProfile{profile}, cfg)
			target, found, reason := resolver.ResolveModel(model, profile.ChannelUID, profile.ChannelKind, profile.MetricsKey,
				CapabilityFloor{MinContextTokens: 64_000, NeedsVision: true})
			require.Equal(t, tt.probed, found)
			require.Equal(t, tt.reason, reason)
			require.Equal(t, model, target.Model)
		})
	}
}

func TestModelResolverEnumeratesDistinctProbedModelsAndLimitsFanout(t *testing.T) {
	const best, alternative = "fixture-catalog-best", "fixture-catalog-alternate"
	profiles := []ModelProfile{
		makeModelProfile(best, ModelFamilyClaude, QualityTierHigh, 128_000, false, true, false, true, 50),
		makeModelProfile(best, ModelFamilyClaude, QualityTierHigh, 128_000, false, true, false, true, 60),
		makeModelProfile(alternative, ModelFamilyClaude, QualityTierHigh, 128_000, false, true, false, true, 90),
		makeModelProfile("fixture-unprobed", ModelFamilyClaude, QualityTierPremium, 128_000, true, true, true, false, 10),
		makeModelProfile("fixture-other-protocol", ModelFamilyClaude, QualityTierPremium, 128_000, true, true, true, true, 10),
	}
	profiles[1].MetricsKey = "other-binding"
	profiles[4].ChannelKind = "responses"
	resolver := newTestResolver(t, profiles)
	floor := CapabilityFloor{NeedsVision: true}
	all := resolver.ResolveModelsAnyEndpointWithFloor("catalog-request", "ch_test", "messages", floor, 0)
	require.Len(t, all, 2)
	require.Equal(t, best, all[0].profile.ModelID)
	require.Equal(t, alternative, all[1].profile.ModelID)
	limited := resolver.ResolveModelsAnyEndpointWithFloor("catalog-request", "ch_test", "messages", floor, 1)
	require.Len(t, limited, 1)
	require.Equal(t, best, limited[0].profile.ModelID)
	_, found, reason := resolver.ResolveModelAnyEndpointWithFloor(best, "ch_test", "chat", floor)
	require.False(t, found)
	require.Equal(t, "no_probed_model_profiles", reason)
	withoutStore := NewModelResolver(nil, nil)
	_, found, reason = withoutStore.ResolveModelAnyEndpointWithFloor(best, "ch_test", "messages", floor)
	require.False(t, found)
	require.Equal(t, "model_profile_store_unavailable", reason)
}
