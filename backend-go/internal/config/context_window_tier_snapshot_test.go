package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContextWindowTierSnapshotsDoNotChangeFutureRoutingLimits(t *testing.T) {
	const model = "fixture-tiered-model"
	capability := UpstreamModelCapability{ContextWindowTokens: 96000, ContextWindowTiers: []int{96000, 128000}}
	channelCapability := capability
	channelCapability.ContextWindowTiers = []int{96000, 160000}
	manager := &ConfigManager{config: Config{
		UpstreamModelCapabilities: map[string]UpstreamModelCapability{model: capability},
		ChatUpstream: []UpstreamConfig{{
			ModelCapabilities: map[string]UpstreamModelCapability{model: channelCapability},
		}},
	}}

	configSnapshot := manager.GetConfig()
	configSnapshot.UpstreamModelCapabilities[model].ContextWindowTiers[1] = 220000
	upstreamSnapshot := manager.GetUpstreamByIndex("Chat", 0)
	require.NotNil(t, upstreamSnapshot)
	upstreamSnapshot.ModelCapabilities[model].ContextWindowTiers[1] = 250000

	next := manager.GetConfig()
	assert.Equal(t, 128000, next.UpstreamModelCapabilities[model].MaxKnownWindowTokens())
	assert.Equal(t, 160000, next.ChatUpstream[0].ModelCapabilities[model].MaxKnownWindowTokens())
}
