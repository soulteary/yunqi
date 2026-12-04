package config

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAccountChannelChangesRejectInvalidAdditionsBeforeAnyCommit(t *testing.T) {
	const account = "account-fixture"
	const currentUID = "existing-messages-fixture"
	const oldKey = "fixture-original"
	const newKey = "fixture-updated"
	manager := newLogicalTestCM(t, func(cfg *Config) {
		cfg.Upstream = []UpstreamConfig{{
			AccountUID: account, ChannelUID: currentUID, Name: "fixture messages",
			AutoManaged: true, ServiceType: "claude", BaseURL: "https://gateway.example.test/v1",
			APIKeys: []string{oldKey},
		}}
	})
	before := manager.GetConfig()
	disk, err := os.ReadFile(manager.configFile)
	require.NoError(t, err)

	update := AccountChannelUpdate{
		ChannelUID: currentUID, Name: "updated fixture messages", APIKeys: []string{newKey},
		BaseURLs: []string{"https://gateway.example.test/v1"},
	}
	validAddition := func(kind string) AccountChannelAddition {
		return AccountChannelAddition{Kind: kind, Upstream: UpstreamConfig{
			AccountUID: account, ChannelUID: "added-" + kind, Name: "fixture " + kind,
			AutoManaged: true, ServiceType: "openai", BaseURL: "https://gateway.example.test/v1",
			APIKeys: []string{newKey},
		}}
	}
	for _, tc := range []struct {
		name string
		edit func(*AccountChannelAddition)
	}{
		{"unsupported kind", func(a *AccountChannelAddition) { a.Kind = "unknown" }},
		{"wrong account", func(a *AccountChannelAddition) { a.Upstream.AccountUID = "other-fixture" }},
		{"wrong provider", func(a *AccountChannelAddition) { a.Upstream.ProviderID = "other-provider" }},
		{"missing stable identity", func(a *AccountChannelAddition) { a.Upstream.ChannelUID = "" }},
		{"missing credentials", func(a *AccountChannelAddition) { a.Upstream.APIKeys = nil }},
		{"reused channel identity", func(a *AccountChannelAddition) { a.Upstream.ChannelUID = currentUID }},
		{"invalid authentication header", func(a *AccountChannelAddition) { a.Upstream.AuthHeader = "Invalid Header Name" }},
		{"negative request timeout", func(a *AccountChannelAddition) { a.Upstream.RequestTimeoutMs = -1 }},
		{"negative rate limit", func(a *AccountChannelAddition) { a.Upstream.RateLimitRPM = -1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := validAddition("vectors")
			tc.edit(&invalid)
			require.Error(t, manager.ApplyAccountChannelChanges(account, []AccountChannelUpdate{update},
				[]AccountChannelAddition{validAddition("images"), invalid}))
			current := manager.GetConfig()
			require.Equal(t, before.Upstream, current.Upstream)
			require.Empty(t, current.ImagesUpstream)
			require.Empty(t, current.VectorsUpstream)
			persisted, err := os.ReadFile(manager.configFile)
			require.NoError(t, err)
			require.Equal(t, disk, persisted)
		})
	}

	require.NoError(t, manager.ApplyAccountChannelChanges(account, []AccountChannelUpdate{update},
		[]AccountChannelAddition{validAddition("images"), validAddition("vectors")}))
	after := manager.GetConfig()
	require.Len(t, after.Upstream, 1)
	require.Equal(t, currentUID, after.Upstream[0].ChannelUID)
	require.Equal(t, []string{newKey}, after.Upstream[0].APIKeys)
	require.Len(t, after.ImagesUpstream, 1)
	require.Len(t, after.VectorsUpstream, 1)
	require.Equal(t, "added-images", after.ImagesUpstream[0].ChannelUID)
	require.Equal(t, "added-vectors", after.VectorsUpstream[0].ChannelUID)
	require.Equal(t, account, after.ImagesUpstream[0].AccountUID)
	require.Equal(t, account, after.VectorsUpstream[0].AccountUID)
}
