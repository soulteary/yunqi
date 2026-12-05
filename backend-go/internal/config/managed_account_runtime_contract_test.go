package config

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func managedRuntimeFixture(t *testing.T, provider string) *ConfigManager {
	t.Helper()
	manager := newLogicalTestCM(t, nil)
	manager.CloseWatcher()
	seedManagedProvider(manager, "fixture-account", "fixture-credential", provider, "fixture-inference-key")
	return manager
}

func reloadManagedRuntimeFixture(t *testing.T, manager *ConfigManager) *ConfigManager {
	t.Helper()
	reloaded, err := NewConfigManager(manager.configFile, filepath.Join(t.TempDir(), "backups"))
	require.NoError(t, err)
	reloaded.CloseWatcher()
	t.Cleanup(func() { require.NoError(t, reloaded.Close()) })
	return reloaded
}

func TestManagedRuntimeCompsharePolicyUpdatesDisabledCredentialWithoutRestoringIt(t *testing.T) {
	const account, credential, key = "fixture-account", "fixture-credential", "fixture-inference-key"
	manager := managedRuntimeFixture(t, "compshare")
	blacklistTestKey(t, manager, key, "insufficient_balance")
	require.NoError(t, manager.BindManagedAccountCompshareConsole(account, credential, CompshareConsoleCredential{
		Cookie: " fixture-cookie ", ConcurrencyLimit: 7,
	}))
	require.NoError(t, manager.ClearManagedAccountCompshareConsole(account, credential))

	channels := manager.GetAccountChannels(account)
	require.Len(t, channels, 1)
	require.NotContains(t, channels[0].Upstream.APIKeys, key)
	require.Len(t, channels[0].Upstream.DisabledAPIKeys, 1)
	disabled := channels[0].Upstream.DisabledAPIKeys[0]
	require.Equal(t, key, disabled.Key)
	require.NotNil(t, disabled.Config)
	require.Equal(t, 7, disabled.Config.RateLimitMaxConcurrent)
	stored, found := reloadManagedRuntimeFixture(t, manager).GetManagedAccountCredential(account, credential)
	require.True(t, found)
	require.Nil(t, stored.CompshareConsole)
}

func TestManagedRuntimeConsoleDetachPreservesTheInferenceCredential(t *testing.T) {
	const account, credential, key = "fixture-account", "fixture-credential", "fixture-inference-key"
	for _, provider := range []string{"kimi", "mimo"} {
		t.Run(provider, func(t *testing.T) {
			manager := managedRuntimeFixture(t, provider)
			const token = "fixture-console-session"
			switch provider {
			case "kimi":
				require.NoError(t, manager.BindManagedAccountKimiConsole(account, credential, KimiConsoleCredential{AccessToken: token}))
				stored, found := manager.GetManagedAccountCredential(account, credential)
				require.True(t, found)
				require.Equal(t, token, stored.KimiConsole.AccessToken)
				require.NoError(t, manager.ClearManagedAccountKimiConsole(account, credential))
			case "mimo":
				require.NoError(t, manager.BindManagedAccountMiMoConsole(account, credential, key, MiMoConsoleCredential{Cookie: token}))
				stored, found := manager.GetManagedAccountCredential(account, credential)
				require.True(t, found)
				require.Equal(t, token, stored.MiMoConsole.Cookie)
				require.NoError(t, manager.ClearManagedAccountMiMoConsole(account, credential))
			}
			reloaded := reloadManagedRuntimeFixture(t, manager)
			channels := reloaded.GetAccountChannels(account)
			require.Len(t, channels, 1)
			require.Equal(t, []string{key}, channels[0].Upstream.APIKeys)
			accountID, credentialID := reloaded.FindCredentialByAPIKey(key)
			require.Equal(t, account, accountID)
			require.Equal(t, credential, credentialID)
			stored, found := reloaded.GetManagedAccountCredential(account, credential)
			require.True(t, found)
			require.Nil(t, stored.KimiConsole)
			require.Nil(t, stored.MiMoConsole)
		})
	}
}

func TestManagedRuntimeVolcengineUsageSnapshotIsIsolatedAndClearsOnUnbind(t *testing.T) {
	const account, credential = "fixture-account", "fixture-credential"
	manager := managedRuntimeFixture(t, "volcengine")
	require.Nil(t, manager.ResolveVolcenginePlanUsage(account, credential))
	require.NoError(t, manager.SetManagedAccountVolcengineAccessKey(account, credential, "fixture-access-id", "fixture-secret"))
	require.NoError(t, manager.SetManagedAccountVolcenginePlanUsage(account, credential, &VolcenginePlanUsage{
		Daily: &VolcenginePlanUsageWindow{Quota: 30, Used: 10},
	}))
	require.NoError(t, manager.SetManagedAccountVolcenginePlanBuckets(account, credential, []VolcenginePlanBucket{{
		Product: "agent_plan", Edition: "team", Usage: &VolcenginePlanUsage{Monthly: &VolcenginePlanUsageWindow{Quota: 80, Used: 20}},
	}}))

	require.Nil(t, manager.ResolveVolcenginePlanUsage("unrelated-account", credential))
	require.Nil(t, manager.ResolveVolcenginePlanUsage(account, "unrelated-credential"))
	snapshot := manager.ResolveVolcenginePlanUsage(account, "")
	require.NotNil(t, snapshot)
	require.NotNil(t, snapshot.Daily)
	snapshot.Daily.Used = 30
	stored, found := manager.GetManagedAccountCredential(account, credential)
	require.True(t, found)
	require.Equal(t, float64(10), stored.VolcengineAccessKey.Usage.Daily.Used)
	stored.VolcengineAccessKey.Plans[0].Usage.Monthly.Used = 80
	reloaded := reloadManagedRuntimeFixture(t, manager)
	stored, found = reloaded.GetManagedAccountCredential(account, credential)
	require.True(t, found)
	require.Equal(t, float64(20), stored.VolcengineAccessKey.Plans[0].Usage.Monthly.Used)

	require.NoError(t, reloaded.ClearManagedAccountVolcengineAccessKey(account, credential))
	require.Nil(t, reloaded.ResolveVolcenginePlanUsage(account, ""))
	stored, found = reloadManagedRuntimeFixture(t, reloaded).GetManagedAccountCredential(account, credential)
	require.True(t, found)
	require.Nil(t, stored.VolcengineAccessKey)
}

func TestManagedRuntimeNewAPISubscriptionBackfillKeepsStableAccountIdentity(t *testing.T) {
	const subscription = "fixture-subscription"
	cfg := Config{
		Upstream: []UpstreamConfig{{ChannelUID: "fixture-messages", AutoManaged: true, AutoManagedKind: "new_api",
			APIKeyConfigs: []APIKeyConfig{{Key: "fixture-unassigned-key"}, {Key: "fixture-messages-key", SourceSubscriptionUID: " " + subscription + " "}}}},
		ChatUpstream: []UpstreamConfig{{ChannelUID: "fixture-chat", AutoManaged: true, AutoManagedKind: "new_api",
			APIKeyConfigs: []APIKeyConfig{{Key: "fixture-chat-key", SourceSubscriptionUID: subscription}}}},
		ResponsesUpstream: []UpstreamConfig{{ChannelUID: "fixture-owned", AccountUID: "existing-account", AutoManaged: true, AutoManagedKind: "new_api",
			APIKeyConfigs: []APIKeyConfig{{Key: "fixture-existing-key", SourceSubscriptionUID: subscription}}}},
		GeminiUpstream: []UpstreamConfig{{ChannelUID: "fixture-manual",
			APIKeyConfigs: []APIKeyConfig{{Key: "fixture-manual-key", SourceSubscriptionUID: subscription}}}},
		VectorsUpstream: []UpstreamConfig{{ChannelUID: "fixture-missing", AutoManaged: true, AutoManagedKind: "new_api",
			APIKeyConfigs: []APIKeyConfig{{Key: "fixture-missing-key"}}}},
	}
	require.True(t, normalizeNewApiAccountUIDsConfig(&cfg))
	require.NotEmpty(t, cfg.Upstream[0].AccountUID)
	require.Equal(t, cfg.Upstream[0].AccountUID, cfg.ChatUpstream[0].AccountUID)
	require.Equal(t, "existing-account", cfg.ResponsesUpstream[0].AccountUID)
	require.Empty(t, cfg.GeminiUpstream[0].AccountUID)
	require.Empty(t, cfg.VectorsUpstream[0].AccountUID)
	require.False(t, normalizeNewApiAccountUIDsConfig(&cfg))
}

func TestManagedRuntimeAccountDeletionRetainsUnrelatedRoutesAndCredentials(t *testing.T) {
	const account, credential, key = "fixture-account", "fixture-credential", "fixture-inference-key"
	const unrelatedAccount, unrelatedCredential, unrelatedKey = "other-account", "other-credential", "other-inference-key"
	manager := managedRuntimeFixture(t, "kimi")
	manager.config.ManagedAccounts = append(manager.config.ManagedAccounts, ManagedAccountConfig{
		AccountUID: unrelatedAccount, Name: "other account", ProviderID: "mimo",
		Credentials: []ManagedAccountCredential{{CredentialUID: unrelatedCredential, APIKey: unrelatedKey}},
	})
	manager.config.Upstream = append(manager.config.Upstream, UpstreamConfig{
		ChannelUID: "unrelated-route", AccountUID: unrelatedAccount, ProviderID: "mimo",
		Name: "unrelated", BaseURL: "https://unrelated.example.test", ServiceType: "claude",
		AutoManaged: true, APIKeys: []string{unrelatedKey},
		APIKeyConfigs: []APIKeyConfig{{Key: unrelatedKey, CredentialUID: unrelatedCredential}},
	})
	removed, skipped, err := manager.DeleteAccountChannels(account)
	require.NoError(t, err)
	require.Equal(t, []string{"ch-kimi-001"}, removed)
	require.Empty(t, skipped)
	_, _, err = manager.DeleteAccountChannels(account)
	require.Error(t, err)

	reloaded := reloadManagedRuntimeFixture(t, manager)
	require.Empty(t, reloaded.GetAccountChannels(account))
	missingAccount, missingCredential := reloaded.FindCredentialByAPIKey(key)
	require.Empty(t, missingAccount)
	require.Empty(t, missingCredential)
	channels := reloaded.GetAccountChannels(unrelatedAccount)
	require.Len(t, channels, 1)
	require.Equal(t, "unrelated-route", channels[0].Upstream.ChannelUID)
	actualAccount, actualCredential := reloaded.FindCredentialByAPIKey(unrelatedKey)
	require.Equal(t, unrelatedAccount, actualAccount)
	require.Equal(t, unrelatedCredential, actualCredential)
	_, present := reloaded.GetManagedAccountCredential(account, credential)
	require.False(t, present)
}

func TestManagedRuntimeProviderMergePreservesManualAndCanonicalCompatibilityValues(t *testing.T) {
	const site = "https://provider.example.test/v1"
	manager := &ConfigManager{config: Config{
		ManagedAccounts: []ManagedAccountConfig{
			{AccountUID: "legacy-one", ProviderID: "mimo", Name: "legacy one"},
			{AccountUID: "legacy-two", ProviderID: "mimo", Name: "legacy two"},
		},
		Upstream: []UpstreamConfig{
			{AccountUID: "legacy-one", ChannelUID: "manual-route", ProviderID: "mimo", BaseURL: site, APIKeys: []string{"fixture-manual"}},
			{AccountUID: "legacy-one", ChannelUID: "older-route", ProviderID: "mimo", BaseURL: site, AutoManaged: true, APIKeys: []string{"fixture-first"}},
			{AccountUID: "legacy-two", ChannelUID: "canonical-route", ProviderID: "mimo", BaseURL: site, AutoManaged: true, APIKeys: []string{"fixture-second"}},
		},
	}}
	manager.config.Upstream[1].SetCompatSeed(TraitStripEmptyTextBlocks, true)
	manager.config.Upstream[2].SetCompatSeed(TraitStripEmptyTextBlocks, false)
	require.True(t, manager.mergeManagedProviderAccounts())
	require.Len(t, manager.config.Upstream, 2)
	manual, canonical := manager.config.Upstream[0], manager.config.Upstream[1]
	require.Equal(t, "manual-route", manual.ChannelUID)
	require.False(t, manual.AutoManaged)
	require.Equal(t, []string{"fixture-manual"}, manual.APIKeys)
	require.Equal(t, "canonical-route", canonical.ChannelUID)
	require.Equal(t, "legacy-two", manual.AccountUID)
	require.Equal(t, manual.AccountUID, canonical.AccountUID)
	require.ElementsMatch(t, []string{"fixture-first", "fixture-second"}, canonical.APIKeys)
	seed, present := canonical.CompatSeeds[string(TraitStripEmptyTextBlocks)]
	require.True(t, present)
	require.False(t, seed.Enabled)
}

func TestManagedRuntimePlanWritesRequireBoundCredentialWithoutChangingOtherAccounts(t *testing.T) {
	const account, credential = "fixture-account", "fixture-credential"
	manager := managedRuntimeFixture(t, "volcengine")
	require.Error(t, manager.SetManagedAccountVolcengineAccessKey(account, credential, " ", "fixture-secret"))
	require.Error(t, manager.SetManagedAccountVolcenginePlan(account, credential, "agent_plan", "Pro", "running"))
	require.Error(t, manager.SetManagedAccountVolcenginePlanBuckets(account, credential, []VolcenginePlanBucket{{Product: "agent_plan"}}))
	require.Error(t, manager.SetManagedAccountVolcenginePlanUsage(account, credential, &VolcenginePlanUsage{}))
	require.NoError(t, manager.SetManagedAccountVolcengineAccessKey(account, credential, "fixture-id", "fixture-secret"))
	require.Error(t, manager.ClearManagedAccountVolcengineAccessKey(account, "unknown-credential"))
	require.Error(t, manager.ClearManagedAccountVolcengineAccessKey("unknown-account", credential))
	stored, found := manager.GetManagedAccountCredential(account, credential)
	require.True(t, found)
	require.Equal(t, "fixture-id", stored.VolcengineAccessKey.AccessKeyID)
}
