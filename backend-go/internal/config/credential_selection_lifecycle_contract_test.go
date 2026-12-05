package config

import (
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCredentialSelectionRetriesOldestTransientFailureAndHonorsRequestExclusions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := &ConfigManager{
			failedKeysCache: make(map[string]*FailedKey), keyRecoveryTime: time.Minute, maxFailureCount: 1,
		}
		const first, second = "fixture-first-key", "fixture-second-key"
		upstream := &UpstreamConfig{Name: "cooldown fixture", APIKeys: []string{first, second}}
		manager.MarkKeyAsFailed(second, "Messages")
		time.Sleep(time.Millisecond)
		manager.MarkKeyAsFailed(first, "Messages")
		time.Sleep(time.Millisecond)
		key, err := manager.GetNextAPIKey(upstream, nil, "Messages")
		require.NoError(t, err)
		require.Equal(t, second, key)
		key, err = manager.GetNextAPIKey(upstream, map[string]bool{second: true}, "Messages")
		require.NoError(t, err)
		require.Equal(t, first, key)
		key, err = manager.GetNextAPIKey(upstream, nil, "Chat")
		require.NoError(t, err)
		require.Equal(t, first, key)
		_, err = manager.GetNextAPIKey(upstream, map[string]bool{first: true, second: true}, "Messages")
		require.Error(t, err)
	})
}

func TestCredentialSelectionCleanupPreservesRepeatedFailuresForExtendedCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := &ConfigManager{
			stopChan: make(chan struct{}), failedKeysCache: make(map[string]*FailedKey),
			keyRecoveryTime: 40 * time.Second, maxFailureCount: 1,
		}
		t.Cleanup(func() { close(manager.stopChan) })
		go manager.cleanupExpiredFailures()
		synctest.Wait()

		const once, repeated = "fixture-failed-once", "fixture-failed-repeatedly"
		manager.MarkKeyAsFailed(once, "Messages")
		manager.MarkKeyAsFailed(repeated, "Messages")
		manager.MarkKeyAsFailed(repeated, "Messages")
		time.Sleep(time.Minute + time.Second)
		synctest.Wait()
		require.False(t, manager.IsKeyFailed(once, "Messages"))
		require.True(t, manager.IsKeyFailed(repeated, "Messages"))
		manager.mu.RLock()
		_, retained := manager.failedKeysCache[failedKeyCacheKey("Messages", once)]
		manager.mu.RUnlock()
		require.False(t, retained)

		time.Sleep(time.Minute)
		synctest.Wait()
		manager.mu.RLock()
		remaining := len(manager.failedKeysCache)
		manager.mu.RUnlock()
		require.Zero(t, remaining)
	})
}

func TestCredentialModelRestrictionRefreshesExpiredRecordAndRespectsModelScope(t *testing.T) {
	const key = "fixture-model-key"
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	manager := newLogicalTestCM(t, func(cfg *Config) {
		cfg.Upstream = []UpstreamConfig{{
			Name: "model limits", ServiceType: "claude", BaseURL: "https://model-limits.example.test", APIKeys: []string{key},
			DisabledKeyModels: []DisabledKeyModelInfo{{Key: key, Model: " Fixture-Model ", RecoverAt: past, Reason: "old"}},
		}}
	})
	manager.CloseWatcher()
	require.False(t, manager.IsKeyModelDisabled("Messages", 0, key, "fixture-model"))
	future := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	require.NoError(t, manager.DisableKeyModel("Messages", 0, key, "fixture-model", "rate_limit", "retry after provider reset", future))
	route := manager.GetConfig().Upstream[0]
	require.Len(t, route.DisabledKeyModels, 1)
	restriction := route.DisabledKeyModels[0]
	require.Equal(t, future, restriction.RecoverAt)
	require.Equal(t, "rate_limit", restriction.Reason)
	require.Equal(t, "retry after provider reset", restriction.Message)
	require.True(t, manager.IsKeyModelDisabled("Messages", 0, key, "fixture-model"))
	require.False(t, manager.IsKeyModelDisabled("Messages", 0, key, "another-model"))
	require.Contains(t, route.APIKeys, key)
}

func TestCredentialGroupRestrictionFailureKeepsLastSavedModelPolicy(t *testing.T) {
	const key, model = "fixture-group-key", "fixture-model"
	manager := newLogicalTestCM(t, func(cfg *Config) {
		cfg.Upstream = []UpstreamConfig{{
			Name: "group limit", ServiceType: "claude", BaseURL: "https://group-limits.example.test", APIKeys: []string{key},
			APIKeyConfigs: []APIKeyConfig{{Key: key, QuotaGroup: "fixture-quota"}},
		}}
	})
	manager.CloseWatcher()
	validPath := manager.configFile
	missingPath := filepath.Join(t.TempDir(), "missing", "config.json")
	manager.configFile = missingPath
	group, count, err := manager.DisableGroupModel("Messages", 0, key, model)
	require.Error(t, err)
	require.Empty(t, group)
	require.Zero(t, count)
	require.Empty(t, manager.GetConfig().Upstream[0].DisabledGroupModels)

	manager.configFile = validPath
	group, count, err = manager.DisableGroupModel("Messages", 0, key, model)
	require.NoError(t, err)
	require.Equal(t, "fixture-quota", group)
	require.Equal(t, 1, count)
	before := manager.GetConfig().Upstream[0].DisabledGroupModels
	require.Len(t, before, 1)

	manager.configFile = missingPath
	_, _, err = manager.RestoreGroupModel("Messages", 0, key, group, model)
	require.Error(t, err)
	require.Equal(t, before, manager.GetConfig().Upstream[0].DisabledGroupModels)
}
