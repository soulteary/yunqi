package config

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLogicalRuntimeNewProtocolInheritsExistingNetworkPolicy(t *testing.T) {
	manager := newLogicalTestCM(t, nil)
	manager.CloseWatcher()
	const proxy = "http://proxy.example.test:8080"
	policy := &OutboundNetworkConfig{
		ProxyMode: "direct_first", AddressFamily: "ipv4",
		DNS: OutboundDNSConfig{Mode: "bound", Servers: []string{"192.0.2.53:53"}},
	}
	channel, err := manager.CreateLogicalChannel(CreateLogicalChannelInput{
		Name: "private upstream", Kind: LogicalChannelKindLLM, BaseURLs: []string{"https://primary.example.test"},
		Protocols: []CreateLogicalChannelProtocol{{
			Kind: "messages", APIKeys: []string{"fixture-messages-key"},
			OutboundNetwork: policy, ProxyURL: proxy, ProxyPreferDirect: true,
		}},
	})
	require.NoError(t, err)
	enabled := false
	_, err = manager.UpdateLogicalChannel(UpdateLogicalChannelInput{
		LogicalChannelUID: channel.LogicalChannelUID,
		Protocols: []UpdateLogicalChannelProtocol{{
			Kind: "responses", Enabled: &enabled, APIKeys: []string{"fixture-responses-key"},
			BaseURLs: []string{"https://fallback.example.test"}, BaseURL: "https://responses.example.test",
		}},
	})
	require.NoError(t, err)
	state := manager.GetConfig()
	require.Len(t, state.ResponsesUpstream, 1)
	responses := state.ResponsesUpstream[0]
	require.Equal(t, channel.LogicalChannelUID, responses.LogicalChannelUID)
	require.Equal(t, "suspended", responses.Status)
	require.Equal(t, policy, responses.OutboundNetwork)
	require.Equal(t, proxy, responses.ProxyURL)
	require.True(t, responses.ProxyPreferDirect)
	require.Contains(t, responses.GetAllBaseURLs(), "https://fallback.example.test")
	require.Equal(t, "https://responses.example.test", responses.BaseURL)

	reloaded := reloadManagedRuntimeFixture(t, manager)
	state = reloaded.GetConfig()
	require.Equal(t, policy, state.ResponsesUpstream[0].OutboundNetwork)
	require.Equal(t, policy, state.Upstream[0].OutboundNetwork)
	require.Equal(t, proxy, state.ResponsesUpstream[0].ProxyURL)
	require.Equal(t, "suspended", state.ResponsesUpstream[0].Status)
}

func TestLogicalRuntimeProtocolUpdateRetainsPhysicalIdentityAndEnablesRoute(t *testing.T) {
	manager := newLogicalTestCM(t, nil)
	manager.CloseWatcher()
	enabled := false
	channel, err := manager.CreateLogicalChannel(CreateLogicalChannelInput{
		Name: "runtime protocol", Kind: LogicalChannelKindLLM, BaseURLs: []string{"https://shared.example.test"},
		Protocols: []CreateLogicalChannelProtocol{
			{Kind: "chat", APIKeys: []string{"fixture-chat-key"}, Enabled: &enabled},
			{Kind: "messages", APIKeys: []string{"fixture-messages-key"}},
		},
	})
	require.NoError(t, err)
	current := manager.GetConfig().ChatUpstream[0]
	keyConfig := APIKeyConfig{Key: "fixture-chat-key", RateLimitMaxConcurrent: 6}
	enabled = true
	updated, err := manager.UpdateLogicalChannel(UpdateLogicalChannelInput{
		LogicalChannelUID: channel.LogicalChannelUID,
		Protocols: []UpdateLogicalChannelProtocol{{
			Kind: "chat", Enabled: &enabled, ServiceType: "openai",
			APIKeyConfigs: []APIKeyConfig{keyConfig}, BaseURL: "https://chat.example.test",
			BaseURLs:          []string{"https://chat.example.test", "https://standby.example.test"},
			ProxyPreferDirect: true,
		}},
	})
	require.NoError(t, err)
	require.Equal(t, current.ChannelUID, findProtocolByKind(updated.Protocols, "chat").ChannelUID)
	require.True(t, findProtocolByKind(updated.Protocols, "chat").Enabled)
	cfg := reloadManagedRuntimeFixture(t, manager).GetConfig()
	chat := cfg.ChatUpstream[0]
	require.Equal(t, current.ChannelUID, chat.ChannelUID)
	require.Equal(t, "active", chat.Status)
	require.Equal(t, "https://chat.example.test", chat.BaseURL)
	require.Contains(t, chat.GetAllBaseURLs(), "https://standby.example.test")
	require.True(t, chat.ProxyPreferDirect)
	require.Equal(t, 6, chat.APIKeyConfigs[0].RateLimitMaxConcurrent)
	require.Equal(t, []string{"fixture-messages-key"}, cfg.Upstream[0].APIKeys)
}

func TestPhysicalRuntimeChangesKeepCredentialHistoryAndRestoreRetiredKey(t *testing.T) {
	const dropped, restored = "fixture-dropped-key", "fixture-restored-key"
	manager := newLogicalTestCM(t, nil)
	manager.CloseWatcher()
	require.NoError(t, manager.AddUpstream(UpstreamConfig{
		Name: "key history", ServiceType: "claude", BaseURL: "https://history.example.test", APIKeys: []string{dropped},
		HistoricalAPIKeys: []string{dropped, restored},
	}))
	route := manager.GetConfig().Upstream[0]
	loc, _, found := manager.FindUpstreamByUID(route.ChannelUID)
	require.True(t, found)
	_, err := UpdateUpstreamByKind(manager, loc, UpstreamUpdate{APIKeys: []string{restored}})
	require.NoError(t, err)
	route = manager.GetConfig().Upstream[0]
	require.Equal(t, []string{restored}, route.APIKeys)
	require.Equal(t, []string{dropped}, route.HistoricalAPIKeys)
	require.NoError(t, AddChannelKeyByKind(manager, loc, dropped))
	require.Error(t, AddChannelKeyByKind(manager, loc, dropped))
	require.Error(t, RemoveChannelKeyByKind(manager, loc, "fixture-unknown-key"))
	require.NoError(t, RemoveChannelKeyByKind(manager, loc, restored))

	route = reloadManagedRuntimeFixture(t, manager).GetConfig().Upstream[0]
	require.Equal(t, []string{dropped}, route.APIKeys)
	require.Equal(t, []string{restored}, route.HistoricalAPIKeys)
}

func TestPhysicalRuntimeSettingsPersistAndInvalidBatchLeavesPriorSettings(t *testing.T) {
	manager := newLogicalTestCM(t, nil)
	manager.CloseWatcher()
	require.NoError(t, manager.AddUpstream(UpstreamConfig{
		Name: "runtime policy", ServiceType: "claude", BaseURL: "https://runtime-policy.example.test", APIKeys: []string{"fixture-key"},
	}))
	route := manager.GetConfig().Upstream[0]
	loc, _, found := manager.FindUpstreamByUID(route.ChannelUID)
	require.True(t, found)
	promotedUntil := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	_, err := UpdateUpstreamByKind(manager, loc, UpstreamUpdate{
		Racing:         &ChannelRacingConfig{Enabled: boolPtr(false)},
		BalanceCheck:   &ChannelBalanceCheckConfig{Enabled: boolPtr(true), Provider: BalanceProviderSub2API, IntervalMinutes: 60},
		PromotionUntil: &promotedUntil, NoVision: boolPtr(true), NormalizeSystemRoleToTopLevel: boolPtr(true),
	})
	require.NoError(t, err)
	reloaded := reloadManagedRuntimeFixture(t, manager)
	state := reloaded.GetConfig()
	route = state.Upstream[0]
	require.NotNil(t, route.PromotionUntil)
	require.True(t, promotedUntil.Equal(*route.PromotionUntil))
	require.False(t, state.ResolveRacingPolicy(&route))
	require.Equal(t, BalanceProviderSub2API, route.BalanceCheck.Provider)
	require.True(t, route.NoVision)
	require.True(t, route.NormalizeSystemRoleToTopLevel)

	before, err := os.ReadFile(manager.configFile)
	require.NoError(t, err)
	negative := -1
	_, err = UpdateUpstreamByKind(manager, loc, UpstreamUpdate{NoVision: boolPtr(false), RateLimitRPM: &negative})
	require.ErrorContains(t, err, "rateLimitRpm")
	after, err := os.ReadFile(manager.configFile)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.True(t, manager.GetConfig().Upstream[0].NoVision)
}

func TestLogicalRuntimeBackfillIncludesNewRouteAliasesAndUsesSiblingTagEvidence(t *testing.T) {
	const uid = "existing-logical"
	const site, fallback = "https://existing.example.test", "https://fallback.example.test"
	cfg := Config{
		LogicalChannelSchemaVersion: LogicalChannelSchemaVersion,
		LogicalChannels: []LogicalChannel{{
			LogicalChannelUID: uid, Name: "existing policy", SiteIdentity: primarySiteIdentity(site),
			BaseURLs: []string{site}, Kind: LogicalChannelKindLLM,
		}},
		Upstream: []UpstreamConfig{{
			ChannelUID: "message-route", LogicalChannelUID: uid, BaseURL: site, ServiceType: "claude",
		}},
		ChatUpstream: []UpstreamConfig{{
			ChannelUID: "chat-route", BaseURL: site, BaseURLs: []string{site, fallback}, ServiceType: "openai",
		}},
	}
	originalDeriver := logicalChannelTagDeriver
	RegisterLogicalChannelTagDeriver(func(siblings []string) (string, string, string, []string, bool) {
		require.ElementsMatch(t, []string{"message-route", "chat-route"}, siblings)
		return "healthy", "verified", "standard", []string{"text"}, true
	})
	t.Cleanup(func() { RegisterLogicalChannelTagDeriver(originalDeriver) })

	require.True(t, ensureLogicalBackfill(&cfg))
	require.Len(t, cfg.LogicalChannels, 1)
	logical := cfg.LogicalChannels[0]
	require.Equal(t, uid, logical.LogicalChannelUID)
	require.Equal(t, uid, cfg.ChatUpstream[0].LogicalChannelUID)
	require.Equal(t, []string{site, fallback}, logical.BaseURLs)
	require.Equal(t, "healthy", logical.HealthTag)
	require.Equal(t, "verified", logical.QualityTag)
	require.Equal(t, "standard", logical.CostTag)
	require.Equal(t, []string{"text"}, logical.CapabilityTags)
	require.False(t, ensureLogicalBackfill(&cfg))
}

func TestPhysicalRuntimeProtocolSpecificSettingsSurviveReload(t *testing.T) {
	manager := newLogicalTestCM(t, nil)
	manager.CloseWatcher()
	require.NoError(t, manager.AddResponsesUpstream(UpstreamConfig{
		BaseURL: "https://responses-options.example.test", APIKeys: []string{"fixture-responses"},
	}))
	require.NoError(t, manager.AddGeminiUpstream(UpstreamConfig{
		BaseURL: "https://gemini-options.example.test", APIKeys: []string{"fixture-gemini"},
	}))

	_, err := manager.UpdateResponsesUpstream(0, UpstreamUpdate{
		StripCodexClientTools: boolPtr(true), ServiceType: strPtr("responses"),
	})
	require.NoError(t, err)
	_, err = manager.UpdateGeminiUpstream(0, UpstreamUpdate{
		InjectDummyThoughtSignature: boolPtr(true), StripThoughtSignature: boolPtr(true), ServiceType: strPtr("gemini"),
	})
	require.NoError(t, err)

	state := reloadManagedRuntimeFixture(t, manager).GetConfig()
	require.Equal(t, "responses", state.ResponsesUpstream[0].ServiceType)
	require.True(t, state.ResponsesUpstream[0].IsCodexToolCompatEnabled())
	require.False(t, state.ResponsesUpstream[0].StripThoughtSignature)
	require.Equal(t, "gemini", state.GeminiUpstream[0].ServiceType)
	require.True(t, state.GeminiUpstream[0].InjectDummyThoughtSignature)
	require.True(t, state.GeminiUpstream[0].StripThoughtSignature)
	require.False(t, state.GeminiUpstream[0].IsCodexToolCompatEnabled())
}

func TestLogicalRuntimeInvalidNetworkPreservesExistingProtocolsAndPersistedSettings(t *testing.T) {
	manager := newLogicalTestCM(t, nil)
	manager.CloseWatcher()
	invalid := &OutboundNetworkConfig{ProxyMode: "proxy"}
	channel, err := manager.CreateLogicalChannel(CreateLogicalChannelInput{
		Name: "network rollback", Kind: LogicalChannelKindLLM, BaseURLs: []string{"https://rollback.example.test"},
		Protocols: []CreateLogicalChannelProtocol{
			{Kind: "messages", APIKeys: []string{"fixture-messages"}},
			{Kind: "chat", APIKeys: []string{"fixture-chat"}, OutboundNetwork: invalid},
		},
	})
	require.ErrorContains(t, err, "outboundNetwork")
	require.Nil(t, channel)
	require.Empty(t, manager.GetConfig().Upstream)
	require.Empty(t, manager.GetConfig().ChatUpstream)

	channel, err = manager.CreateLogicalChannel(CreateLogicalChannelInput{
		Name: "network rollback", Kind: LogicalChannelKindLLM, BaseURLs: []string{"https://rollback.example.test"},
		Protocols: []CreateLogicalChannelProtocol{
			{Kind: "messages", APIKeys: []string{"fixture-messages"}},
			{Kind: "chat", APIKeys: []string{"fixture-chat"}},
		},
	})
	require.NoError(t, err)
	before, err := os.ReadFile(manager.configFile)
	require.NoError(t, err)
	updated, err := manager.UpdateLogicalChannel(UpdateLogicalChannelInput{
		LogicalChannelUID: channel.LogicalChannelUID, Removals: []string{"messages"},
		Protocols: []UpdateLogicalChannelProtocol{{Kind: "chat", OutboundNetwork: NetworkPatch(invalid)}},
	})
	require.ErrorContains(t, err, "outboundNetwork")
	require.Nil(t, updated)
	state := manager.GetConfig()
	require.Len(t, state.Upstream, 1)
	require.Len(t, state.ChatUpstream, 1)
	require.Nil(t, state.ChatUpstream[0].OutboundNetwork)

	after, err := os.ReadFile(manager.configFile)
	require.NoError(t, err)
	require.Equal(t, before, after)
}
