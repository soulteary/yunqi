package config

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRuntimeConfigSnapshotDetachesRoutingAndObservationState(t *testing.T) {
	routing, balance := true, true
	manager := &ConfigManager{config: Config{
		ContextRouting: ContextRoutingConfig{Enabled: &routing},
		BalanceCheck:   &GlobalBalanceCheckConfig{Enabled: &balance, DefaultIntervalMinutes: 45},
		AgentModelProfiles: map[string]AgentModelProfile{
			"fixture-agent": {ReasoningEfforts: []string{"low", "high"}},
		},
		UpstreamModelCapabilities: map[string]UpstreamModelCapability{
			"fixture-provider": {
				Sources: []string{"fixture-doc"},
				ParamConstraints: &ModelParamConstraints{
					FixedParams:        []string{"temperature"},
					ThinkingFixedValue: map[string]any{"type": "enabled"},
				},
			},
		},
	}}
	snapshot := manager.GetConfig()
	*snapshot.ContextRouting.Enabled = false
	*snapshot.BalanceCheck.Enabled = false
	snapshot.BalanceCheck.DefaultIntervalMinutes = 1
	snapshot.AgentModelProfiles["fixture-agent"].ReasoningEfforts[0] = "changed"
	capability := snapshot.UpstreamModelCapabilities["fixture-provider"]
	capability.Sources[0] = "changed"
	capability.ParamConstraints.FixedParams[0] = "changed"
	capability.ParamConstraints.ThinkingFixedValue["type"] = "changed"

	current := manager.GetConfig()
	require.True(t, *current.ContextRouting.Enabled)
	require.True(t, *current.BalanceCheck.Enabled)
	require.Equal(t, 45, current.BalanceCheck.DefaultIntervalMinutes)
	require.Equal(t, []string{"low", "high"}, current.AgentModelProfiles["fixture-agent"].ReasoningEfforts)
	capability = current.UpstreamModelCapabilities["fixture-provider"]
	require.Equal(t, []string{"fixture-doc"}, capability.Sources)
	require.Equal(t, []string{"temperature"}, capability.ParamConstraints.FixedParams)
	require.Equal(t, "enabled", capability.ParamConstraints.ThinkingFixedValue["type"])
}

func TestRuntimeUpstreamCloneDetachesLearnedCapabilitiesAndQuotaMetadata(t *testing.T) {
	normalized, racing, noRacing := true, true, false
	rate, capRate := 1.5, 2.25
	now := time.Date(2026, time.July, 1, 3, 0, 0, 0, time.UTC)
	updated, expires, promote := now, now.Add(time.Hour), now.Add(2*time.Hour)
	source := UpstreamConfig{
		EmbeddingCapabilities: map[string]EmbeddingCapability{
			"fixture-vector": {SupportedDimensions: []int{128, 256}, Normalized: &normalized},
		},
		APIKeyConfigs: []APIKeyConfig{{
			GroupMultiplier: &rate, MaxGroupMultiplier: &capRate,
			MultiplierUpdatedAt: &updated, MultiplierExpiresAt: &expires,
		}},
		LearnedCompatTraits:       map[string]bool{"fixture-trait": true},
		LearnedRejectedBetaTokens: []string{"fixture-beta"},
		PromotionUntil:            &promote,
		Racing:                    &ChannelRacingConfig{Enabled: &racing},
	}
	cloned := source.Clone()
	embedding := cloned.EmbeddingCapabilities["fixture-vector"]
	embedding.SupportedDimensions[0] = 512
	*embedding.Normalized = false
	entry := cloned.APIKeyConfigs[0]
	*entry.GroupMultiplier = 9
	*entry.MaxGroupMultiplier = 10
	*entry.MultiplierUpdatedAt = now.Add(time.Minute)
	*entry.MultiplierExpiresAt = now.Add(time.Minute)
	cloned.LearnedCompatTraits["fixture-trait"] = false
	cloned.LearnedRejectedBetaTokens[0] = "changed"
	*cloned.PromotionUntil = now
	cloned.Racing.Enabled = &noRacing

	original := source.EmbeddingCapabilities["fixture-vector"]
	require.Equal(t, []int{128, 256}, original.SupportedDimensions)
	require.True(t, *original.Normalized)
	require.Equal(t, 1.5, *source.APIKeyConfigs[0].GroupMultiplier)
	require.Equal(t, 2.25, *source.APIKeyConfigs[0].MaxGroupMultiplier)
	require.Equal(t, now, *source.APIKeyConfigs[0].MultiplierUpdatedAt)
	require.Equal(t, now.Add(time.Hour), *source.APIKeyConfigs[0].MultiplierExpiresAt)
	require.True(t, source.LearnedCompatTraits["fixture-trait"])
	require.Equal(t, []string{"fixture-beta"}, source.LearnedRejectedBetaTokens)
	require.Equal(t, now.Add(2*time.Hour), *source.PromotionUntil)
	require.True(t, *source.Racing.Enabled)
}

func TestRuntimeChannelStatusKeepsAdministrativeIntentSeparate(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		channel   *UpstreamConfig
		runtime   string
		effective string
	}{
		{"missing channel", nil, "unknown", "unknown"},
		{"configured without credentials", &UpstreamConfig{}, "no_active_keys", "degraded"},
		{"available default channel", &UpstreamConfig{APIKeys: []string{"fixture-active"}}, "ready", "active"},
		{"configured suspension", &UpstreamConfig{Status: "suspended", APIKeys: []string{"fixture-active"}}, "ready", "suspended"},
		{"partially disabled", &UpstreamConfig{APIKeys: []string{"fixture-active"}, DisabledAPIKeys: []DisabledKeyInfo{{Key: "fixture-disabled"}}}, "disabled_keys_present", "active"},
		{"fully disabled credentials", &UpstreamConfig{DisabledAPIKeys: []DisabledKeyInfo{{Key: "fixture-disabled"}}}, "disabled_keys_present", "degraded"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			require.Equal(t, scenario.runtime, GetChannelRuntimeState(scenario.channel))
			require.Equal(t, scenario.effective, GetChannelEffectiveState(scenario.channel))
		})
	}
}
