package autopilot

import (
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/keypool"
	"github.com/soulteary/yunqi/internal/ratelimit"
	"github.com/stretchr/testify/require"
)

func TestManagerRefreshRateLimitMappingsKeepsProtocolsAndExplicitLimitsSeparate(t *testing.T) {
	const key = "fixture-key"
	keyConfig := config.APIKeyConfig{Key: key, QuotaGroup: "fixture-limit-group"}
	scope := keypool.LimiterScopeFor(key, keyConfig)
	channel := func(uid, service string) []config.UpstreamConfig {
		return []config.UpstreamConfig{{ChannelUID: uid, Name: uid, BaseURL: "https://" + uid + ".invalid", APIKeys: []string{key}, APIKeyConfigs: []config.APIKeyConfig{keyConfig}, ServiceType: service}}
	}
	configured := config.Config{
		Upstream:          channel("fixture-messages", "claude"),
		ResponsesUpstream: channel("fixture-responses", "responses"),
		GeminiUpstream:    channel("fixture-gemini", "gemini"),
		ChatUpstream:      channel("fixture-chat", "openai"),
		ImagesUpstream:    channel("fixture-images", "openai"),
		VectorsUpstream:   channel("fixture-vectors", "openai"),
		AutopilotRouting:  activeRoutingCfg(),
	}
	configured.GeminiUpstream[0].RateLimitRPM = 80
	manager, cleanup := createTestConfigManager(t, configured)
	t.Cleanup(cleanup)
	store, err := NewProfileStoreWithDB(newTestDB(t))
	require.NoError(t, err)
	autopilot, err := NewManager(store, nil, manager, ManagerConfig{QuietLogs: true})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, autopilot.Close()) })
	autopilot.RefreshRateLimitMappings()
	limiters := ratelimit.NewManager()
	t.Cleanup(limiters.Stop)
	applier := NewRateLimitApplier(autopilot.RateLimitDiscoverer(), limiters, manager.GetAutopilotRouting, true)
	autopilot.SetRateLimitApplier(applier)
	autopilot.RefreshRateLimitMappings()

	for _, test := range []struct {
		uid, apiType string
		rpm          int
	}{
		{"fixture-messages", "Messages", 31}, {"fixture-responses", "Responses", 32}, {"fixture-gemini", "Gemini", 33},
		{"fixture-chat", "Chat", 34}, {"fixture-images", "Images", 35}, {"fixture-vectors", "Vectors", 36},
	} {
		endpoint := GenerateEndpointUID(test.uid, "https://"+test.uid+".invalid", KeyHashFromAPIKey(key))
		binding := applier.mappings[endpoint]
		require.Equal(t, test.apiType+":0:"+scope, binding.LimiterKey)
		if test.apiType == "Gemini" {
			require.True(t, binding.ExplicitRPM)
			require.Equal(t, 80, binding.LimiterConfig.RPM)
		}
		observeHeaderRPM(autopilot.RateLimitDiscoverer(), endpoint, test.rpm)
	}
	require.Len(t, applier.mappings, 6)
	applier.Apply()
	chat := limiters.GetScoped("Chat", 0, scope)
	images := limiters.GetScoped("Images", 0, scope)
	require.NotNil(t, chat)
	require.NotNil(t, images)
	require.Equal(t, 34, chat.GetRPM())
	require.Equal(t, 35, images.GetRPM())
	require.Nil(t, limiters.GetScoped("Gemini", 0, scope))

	current := manager.GetConfig()
	current.ChatUpstream = nil
	manager.ReloadFromMemory(&current)
	autopilot.RefreshRateLimitMappings()
	applier.Apply()
	require.Len(t, applier.mappings, 5)
	require.Zero(t, chat.GetRPM())
	require.Equal(t, 35, images.GetRPM())
}
