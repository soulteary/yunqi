package config

import (
	"testing"

	"github.com/soulteary/yunqi/internal/eventbus"
	"github.com/stretchr/testify/require"
)

func TestLogicalChannelSiblingIDsAreNormalizedAndUnique(t *testing.T) {
	logical := &LogicalChannel{
		Protocols: []LogicalChannelProtocol{
			{ChannelUID: " chat-fixture "}, {ChannelUID: ""},
			{ChannelUID: "responses-fixture"}, {ChannelUID: "chat-fixture"},
		},
	}
	require.Equal(t, []string{"chat-fixture", "responses-fixture"}, logical.SiblingChannelUIDs())
	require.Nil(t, (*LogicalChannel)(nil).SiblingChannelUIDs())
	require.Nil(t, (*ConfigManager)(nil).LogicalSiblingChannelUIDs("chat-fixture"))
	require.Nil(t, ListLogicalChannelsByKind(nil, LogicalChannelKindLLM))
}

func TestLogicalChannelRebuildPublishesGroupedRouteState(t *testing.T) {
	const sameSite = "https://shared-site.example.test/v1"
	manager := newLogicalTestCM(t, func(cfg *Config) {
		cfg.Upstream = []UpstreamConfig{
			{ChannelUID: "messages-one", Name: "Messages", BaseURL: sameSite, ServiceType: "claude", APIKeys: []string{"fixture-key"}},
		}
		cfg.ChatUpstream = []UpstreamConfig{
			{ChannelUID: "chat-one", Name: "Chat", BaseURL: sameSite, ServiceType: "openai", APIKeys: []string{"fixture-key"}},
		}
		cfg.ImagesUpstream = []UpstreamConfig{
			{ChannelUID: "images-one", Name: "Images", BaseURL: "https://images-site.example.test/v1", ServiceType: "openai", APIKeys: []string{"fixture-key"}},
		}
	})
	manager.CloseWatcher()
	bus := eventbus.NewBus()
	manager.SetEventBus(bus)
	events, unsubscribe := bus.Subscribe(eventbus.TypeLogicalChannelRebuilt)
	t.Cleanup(unsubscribe)

	manager.RebuildLogicalChannelsAndPublish()
	select {
	case notice := <-events:
		require.NotEmpty(t, notice.UID)
		require.Equal(t, eventbus.ScopeConfig, notice.Scope)
		require.Equal(t, "config", notice.Subject)
		require.EqualValues(t, 2, notice.Payload["logicalChannelCount"])
	default:
		t.Fatal("logical channel rebuild emitted no state event")
	}

	siblings := manager.LogicalSiblingChannelUIDs(" messages-one ")
	require.ElementsMatch(t, []string{"messages-one", "chat-one"}, siblings)
	siblings[0] = "changed by caller"
	require.ElementsMatch(t, []string{"messages-one", "chat-one"}, manager.LogicalSiblingChannelUIDs("chat-one"))
	require.Equal(t, []string{"images-one"}, manager.LogicalSiblingChannelUIDs("images-one"))
	require.Nil(t, manager.LogicalSiblingChannelUIDs("missing"))
	require.Nil(t, manager.LogicalSiblingChannelUIDs(" "))

	snapshot := manager.GetConfig()
	llm := ListLogicalChannelsByKind(&snapshot, LogicalChannelKindLLM)
	require.Len(t, llm, 1)
	require.ElementsMatch(t, []string{"messages-one", "chat-one"}, llm[0].SiblingChannelUIDs())
	require.Empty(t, ListLogicalChannelsByKind(&snapshot, LogicalChannelKindEmbeddings))
}
