package config

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestManagedCredentialDetachPreservesInferenceBindings(t *testing.T) {
	for _, tc := range []struct {
		provider string
		bind     func(*ConfigManager, string, string) error
		clear    func(*ConfigManager, string, string) error
		bound    func(ManagedAccountCredential) bool
	}{
		{
			provider: "kimi",
			bind: func(manager *ConfigManager, account, credential string) error {
				return manager.BindManagedAccountKimiConsole(account, credential, KimiConsoleCredential{AccessToken: "fixture-kimi-token"})
			},
			clear: (*ConfigManager).ClearManagedAccountKimiConsole,
			bound: func(credential ManagedAccountCredential) bool { return credential.KimiConsole != nil },
		},
		{
			provider: "mimo",
			bind: func(manager *ConfigManager, account, credential string) error {
				return manager.BindManagedAccountMiMoConsole(account, credential, "", MiMoConsoleCredential{Cookie: "session=fixture-mimo"})
			},
			clear: (*ConfigManager).ClearManagedAccountMiMoConsole,
			bound: func(credential ManagedAccountCredential) bool { return credential.MiMoConsole != nil },
		},
		{
			provider: "compshare",
			bind: func(manager *ConfigManager, account, credential string) error {
				return manager.BindManagedAccountCompshareConsole(account, credential, CompshareConsoleCredential{Cookie: "session=fixture-compshare"})
			},
			clear: (*ConfigManager).ClearManagedAccountCompshareConsole,
			bound: func(credential ManagedAccountCredential) bool { return credential.CompshareConsole != nil },
		},
		{
			provider: "volcengine",
			bind: func(manager *ConfigManager, account, credential string) error {
				return manager.SetManagedAccountVolcengineAccessKey(account, credential, "fixture-access-id", "fixture-secret-key")
			},
			clear: (*ConfigManager).ClearManagedAccountVolcengineAccessKey,
			bound: func(credential ManagedAccountCredential) bool { return credential.VolcengineAccessKey != nil },
		},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			const account, first, second = "fixture-account", "fixture-credential-one", "fixture-credential-two"
			const keyA, keyB = "fixture-inference-one", "fixture-inference-two"
			base := "https://" + tc.provider + ".invalid"
			managed := ManagedAccountConfig{
				AccountUID: account, ProviderID: tc.provider, Name: "Fixture provider account",
				Credentials: []ManagedAccountCredential{
					{CredentialUID: first, APIKey: keyA}, {CredentialUID: second, APIKey: keyB},
				},
			}
			channel := UpstreamConfig{
				AccountUID: account, ChannelUID: "fixture-channel", ProviderID: tc.provider,
				ServiceType: "claude", AutoManaged: true, BaseURL: base, Status: "active",
				APIKeyConfigs: []APIKeyConfig{{CredentialUID: first, BaseURL: base}, {CredentialUID: second, BaseURL: base}},
			}
			data, err := json.Marshal(Config{ManagedAccounts: []ManagedAccountConfig{managed}, Upstream: []UpstreamConfig{channel}})
			require.NoError(t, err)
			manager := newTestConfigManager(t, string(data))
			require.NoError(t, tc.bind(manager, account, first))
			require.NoError(t, tc.bind(manager, account, second))
			before, exists := manager.GetManagedAccountCredential(account, first)
			require.True(t, exists)
			require.True(t, tc.bound(before))

			require.Error(t, tc.clear(manager, "missing-account", first))
			require.Error(t, tc.clear(manager, account, "missing-credential"))
			require.NoError(t, tc.clear(manager, account, first))
			require.NoError(t, manager.Close())
			reloaded, err := NewConfigManager(manager.configFile, filepath.Join(t.TempDir(), "backups"))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, reloaded.Close()) })

			detached, exists := reloaded.GetManagedAccountCredential(account, first)
			require.True(t, exists)
			require.False(t, tc.bound(detached))
			require.Equal(t, keyA, detached.APIKey)
			sibling, exists := reloaded.GetManagedAccountCredential(account, second)
			require.True(t, exists)
			require.True(t, tc.bound(sibling))
			require.Equal(t, keyB, sibling.APIKey)
			accountUID, credentialUID := reloaded.FindCredentialByAPIKey(keyA)
			require.Equal(t, account, accountUID)
			require.Equal(t, first, credentialUID)
			accountUID, credentialUID = reloaded.FindCredentialByAPIKey("fixture-absent")
			require.Empty(t, accountUID)
			require.Empty(t, credentialUID)
			channels := reloaded.GetAccountChannels(account)
			require.Len(t, channels, 1)
			require.ElementsMatch(t, []string{keyA, keyB}, channels[0].Upstream.APIKeys)
		})
	}
}
