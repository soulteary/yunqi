package config

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLogicalChannelTransactionReplacesProtocolsAndReturnsCleanupIdentities(t *testing.T) {
	manager := newLogicalTestCM(t, nil)
	channel, err := manager.CreateLogicalChannel(CreateLogicalChannelInput{
		Name: "multi-protocol fixture", Kind: LogicalChannelKindLLM, BaseURLs: []string{"https://routing.example.test/v1"},
		Protocols: []CreateLogicalChannelProtocol{
			{Kind: "messages", ServiceType: "claude", APIKeys: []string{"fixture-claude"}},
			{Kind: "chat", ServiceType: "openai", APIKeys: []string{"fixture-chat"}},
		},
	})
	require.NoError(t, err)
	require.Len(t, channel.Protocols, 2)
	uid := channel.LogicalChannelUID
	before := manager.GetConfig()
	messagesRoute := before.Upstream[0].ChannelUID
	chatRoute := before.ChatUpstream[0].ChannelUID

	name, description, website, remark := "renamed fixture", "updated details", "https://docs.example.test", "updated"
	urls := []string{"https://renamed.example.test/v1"}
	tags := []string{"fixture"}
	enabled := false
	header := map[string]string{"X-Fixture": "sandbox"}
	updated, err := manager.UpdateLogicalChannel(UpdateLogicalChannelInput{
		LogicalChannelUID: uid,
		Common: &UpdateLogicalChannelCommon{
			Name: &name, Description: &description, Website: &website, Remark: &remark, Tags: &tags, BaseURLs: &urls,
		},
		Removals: []string{"CHAT"},
		Protocols: []UpdateLogicalChannelProtocol{
			{Kind: "messages", Enabled: &enabled, APIKeys: []string{"fixture-updated"}, Priority: 7,
				RoutePrefix: "internal", SupportedModels: []string{"claude-fixture"}, CustomHeaders: header},
			{Kind: "gemini", ServiceType: "gemini", APIKeys: []string{"fixture-gemini"}},
		},
	})
	require.NoError(t, err)
	require.Equal(t, uid, updated.LogicalChannelUID)
	require.Len(t, updated.Protocols, 2)
	require.Equal(t, name, updated.Name)
	require.Equal(t, description, updated.Description)
	require.Equal(t, website, updated.Website)
	require.Equal(t, remark, updated.Remark)
	require.Equal(t, tags, updated.Tags)

	snapshot := manager.GetConfig()
	require.Empty(t, snapshot.ChatUpstream)
	require.Len(t, snapshot.Upstream, 1)
	require.Len(t, snapshot.GeminiUpstream, 1)
	messages := snapshot.Upstream[0]
	require.Equal(t, messagesRoute, messages.ChannelUID)
	require.Equal(t, uid, messages.LogicalChannelUID)
	require.Equal(t, name, messages.LogicalName)
	require.Equal(t, urls[0], messages.BaseURL)
	require.Equal(t, "suspended", messages.Status)
	require.Equal(t, "internal", messages.RoutePrefix)
	require.Equal(t, header, messages.CustomHeaders)
	require.Equal(t, []string{"fixture-updated"}, messages.APIKeys)
	require.Equal(t, []string{"claude-fixture"}, messages.SupportedModels)
	require.Equal(t, 7, messages.Priority)
	require.Equal(t, uid, snapshot.GeminiUpstream[0].LogicalChannelUID)
	require.Nil(t, manager.GetUpstreamByUID("chat", chatRoute))

	removed, err := manager.DeleteLogicalChannel(uid)
	require.NoError(t, err)
	require.Len(t, removed, 2)
	require.ElementsMatch(t, []string{messagesRoute, snapshot.GeminiUpstream[0].ChannelUID}, []string{removed[0].ChannelUID, removed[1].ChannelUID})
	require.Empty(t, removed[0].LogicalChannelUID)
	require.Empty(t, removed[1].LogicalChannelUID)
	require.Nil(t, manager.GetLogicalChannel(uid))
	require.Empty(t, manager.ListLogicalChannelsWithKind(LogicalChannelKindLLM))
	deleted := manager.GetConfig()
	require.Empty(t, deleted.Upstream)
	require.Empty(t, deleted.GeminiUpstream)
}

func TestLogicalChannelTransactionRollsBackWhenFinalProtocolIsInvalid(t *testing.T) {
	manager := newLogicalTestCM(t, nil)
	channel, err := manager.CreateLogicalChannel(CreateLogicalChannelInput{
		Name: "preserved fixture", Kind: LogicalChannelKindLLM, BaseURLs: []string{"https://preserved.example.test/v1"},
		Protocols: []CreateLogicalChannelProtocol{
			{Kind: "messages", ServiceType: "claude", APIKeys: []string{"fixture-original"}},
			{Kind: "responses", ServiceType: "responses", APIKeys: []string{"fixture-original"}},
		},
	})
	require.NoError(t, err)
	before := manager.GetConfig()
	savedBefore, err := os.ReadFile(manager.configFile)
	require.NoError(t, err)
	name := "transaction rollback fixture"
	_, err = manager.UpdateLogicalChannel(UpdateLogicalChannelInput{
		LogicalChannelUID: channel.LogicalChannelUID, Common: &UpdateLogicalChannelCommon{Name: &name},
		Removals: []string{"responses"},
		Protocols: []UpdateLogicalChannelProtocol{
			{Kind: "messages", APIKeys: []string{"fixture-should-disappear"}, Status: "suspended"},
			{Kind: "unsupported"},
		},
	})
	require.Error(t, err)
	after := manager.GetConfig()
	require.Equal(t, before.Upstream, after.Upstream)
	require.Equal(t, before.ResponsesUpstream, after.ResponsesUpstream)
	require.Equal(t, channel.Name, manager.GetLogicalChannel(channel.LogicalChannelUID).Name)
	savedAfter, err := os.ReadFile(manager.configFile)
	require.NoError(t, err)
	require.Equal(t, savedBefore, savedAfter)

	_, err = manager.DeleteLogicalChannel("missing-logical-channel")
	require.Error(t, err)
	require.Len(t, manager.ListLogicalChannelsByKind(LogicalChannelKindLLM), 1)
}

func TestLogicalChannelTransactionKeepsImageAndVectorChannelsIsolated(t *testing.T) {
	manager := newLogicalTestCM(t, nil)
	// Compare snapshots produced by these transactions before any file reload.
	manager.CloseWatcher()
	for _, tc := range []struct {
		kind      LogicalChannelKind
		protocol  string
		otherKind string
	}{
		{LogicalChannelKindImages, "images", "vectors"},
		{LogicalChannelKindEmbeddings, "vectors", "images"},
	} {
		input := CreateLogicalChannelInput{
			Name: tc.protocol, Kind: tc.kind, BaseURLs: []string{"https://" + tc.protocol + ".example.test/v1"},
			Protocols: []CreateLogicalChannelProtocol{{Kind: tc.otherKind, ServiceType: "openai", APIKeys: []string{"fixture-key"}}},
		}
		_, err := manager.CreateLogicalChannel(input)
		require.Error(t, err)
		require.Empty(t, manager.ListLogicalChannelsWithKind(tc.kind))

		input.Protocols[0].Kind = tc.protocol
		logical, err := manager.CreateLogicalChannel(input)
		require.NoError(t, err)
		require.Len(t, logical.Protocols, 1)
		require.Equal(t, tc.protocol, logical.Protocols[0].Kind)
		require.Len(t, manager.ListLogicalChannelsWithKind(tc.kind), 1)
	}
	before := manager.GetConfig()
	require.Len(t, before.ImagesUpstream, 1)
	require.Len(t, before.VectorsUpstream, 1)
	_, err := manager.UpdateLogicalChannel(UpdateLogicalChannelInput{
		LogicalChannelUID: before.ImagesUpstream[0].LogicalChannelUID, Removals: []string{"images"},
	})
	require.Error(t, err)
	require.Equal(t, before.ImagesUpstream, manager.GetConfig().ImagesUpstream)

	removed, err := manager.DeleteLogicalChannel(before.ImagesUpstream[0].LogicalChannelUID)
	require.NoError(t, err)
	require.Len(t, removed, 1)
	require.Equal(t, before.ImagesUpstream[0].ChannelUID, removed[0].ChannelUID)
	require.Empty(t, manager.GetConfig().ImagesUpstream)
	require.Equal(t, before.VectorsUpstream, manager.GetConfig().VectorsUpstream)
	removed, err = manager.DeleteLogicalChannel(before.VectorsUpstream[0].LogicalChannelUID)
	require.NoError(t, err)
	require.Len(t, removed, 1)
	require.Equal(t, before.VectorsUpstream[0].ChannelUID, removed[0].ChannelUID)
	require.Empty(t, manager.GetConfig().VectorsUpstream)
}
