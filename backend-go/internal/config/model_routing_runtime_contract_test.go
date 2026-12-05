package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestModelRoutingUsesMappedIdentityAndKeepsResolvedCapabilitiesIsolated(t *testing.T) {
	const requested = "fixture-large-request"
	const mapped = "fixture-short-model-4.5"
	const canonical = "fixture-short-model-4-5"
	global := map[string]UpstreamModelCapability{
		requested: {ContextWindowTokens: 500000},
		canonical: {
			ContextWindowTokens: 32000, ContextWindowTiers: []int{32000, 64000},
			Capabilities: map[string]bool{"tools": true}, ReasoningEfforts: []string{"low", "high"},
		},
	}
	resolved := ResolveMappedUpstreamCapability(requested, mapped, nil, global)
	require.True(t, resolved.Known)
	require.Equal(t, "global", resolved.Source)
	require.Equal(t, requested, resolved.RequestModel)
	require.Equal(t, canonical, resolved.MatchedPattern)
	require.Equal(t, 32000, resolved.Capability.ContextWindowTokens)
	require.Equal(t, 64000, resolved.Capability.MaxKnownWindowTokens())

	resolved.Capability.ContextWindowTiers[1] = 1
	resolved.Capability.ReasoningEfforts[0] = "changed"
	resolved.Capability.Capabilities["tools"] = false
	again := ResolveMappedUpstreamCapability(requested, mapped, nil, global)
	require.Equal(t, 64000, again.Capability.MaxKnownWindowTokens())
	require.Equal(t, []string{"low", "high"}, again.Capability.ReasoningEfforts)
	require.True(t, again.Capability.Capabilities["tools"])
	require.False(t, ResolveMappedUpstreamCapability(requested, "fixture-unknown-target", nil, global).Known)
	require.Equal(t, 500000, ResolveMappedUpstreamCapability(requested, "", nil, global).Capability.ContextWindowTokens)
}

func TestModelRoutingAdaptiveReasoningReplacesLegacyControlAndPreservesOtherOutputSettings(t *testing.T) {
	request := map[string]interface{}{
		"reasoning": map[string]interface{}{"effort": "low"}, "reasoning_effort": "low",
		"thinking":      map[string]interface{}{"type": "enabled", "budget_tokens": 1024, "effort": "low"},
		"output_config": map[string]interface{}{"format": "json"},
	}
	upstream := &UpstreamConfig{ServiceType: "claude"}
	ApplyReasoningParamStyleForModel(request, EffectiveReasoningParamStyle(upstream), "high", " adaptive ")
	require.Equal(t, map[string]interface{}{
		"thinking": map[string]interface{}{"type": "adaptive"}, "output_config": map[string]interface{}{"format": "json", "effort": "high"},
	}, request)

	unconfigured := map[string]interface{}{}
	ApplyReasoningParamStyleForModel(unconfigured, "thinking", "medium", "adaptive")
	require.Equal(t, map[string]interface{}{"effort": "medium"}, unconfigured["output_config"])
	ApplyReasoningParamStyleForModel(unconfigured, "thinking", "off", "adaptive")
	require.Equal(t, map[string]interface{}{"thinking": map[string]interface{}{"type": "disabled"}}, unconfigured)
	require.True(t, ThinkingModeRejectsManualControl(" adaptive_always_on "))
	require.False(t, ThinkingModeRejectsManualControl("adaptive"))
}

func TestModelRoutingContextSafeDefaultsAndExplicitLimits(t *testing.T) {
	defaults := ContextRoutingConfig{}
	require.True(t, defaults.IsContextRoutingEnabled())
	require.Equal(t, DefaultOutputReserveTokens, defaults.EffectiveOutputReserveTokens())
	require.Equal(t, DefaultUnknownSafeWindowTokens, defaults.EffectiveUnknownSafeWindowTokens())

	config := ContextRoutingConfig{Enabled: boolPtr(false), DefaultOutputReserveTokens: 1024, UnknownSafeWindowTokens: 8192}
	require.False(t, config.IsContextRoutingEnabled())
	require.Equal(t, 1024, config.EffectiveOutputReserveTokens())
	require.Equal(t, 8192, config.EffectiveUnknownSafeWindowTokens())
}
