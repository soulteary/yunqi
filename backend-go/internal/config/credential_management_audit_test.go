package config

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCredentialManagementAuditPersistsKeyRecoveryAndMetadata(t *testing.T) {
	cm := newGroupModelTestConfigManager(t)
	cm.CloseWatcher()

	pause := auditTestContext("pause-primary")
	require.NoError(t, cm.SuspendKeyAudited(pause, "Messages", 0, "sk-a1"))
	channel := cm.GetConfig().Upstream[0]
	require.Contains(t, channel.APIKeys, "sk-a1")
	primary := requireAuditCredential(t, channel, "sk-a1")
	require.Equal(t, "account-a", primary.QuotaGroup)
	require.NotNil(t, primary.Enabled)
	require.False(t, *primary.Enabled)

	resume := auditTestContext("resume-primary")
	require.NoError(t, cm.ResumeKeyAudited(resume, "Messages", 0, "sk-a1"))
	channel = cm.GetConfig().Upstream[0]
	primary = requireAuditCredential(t, channel, "sk-a1")
	require.Equal(t, "account-a", primary.QuotaGroup)
	require.Nil(t, primary.Enabled)

	pauseSingle := auditTestContext("pause-single")
	require.NoError(t, cm.SuspendKeyAudited(pauseSingle, "Messages", 0, "sk-single"))
	blacklistOne := auditTestContext("blacklist-one")
	blacklistTwo := auditTestContext("blacklist-two")
	require.NoError(t, cm.BlacklistKeyAudited(blacklistOne, "Messages", 0, "sk-b", "manual", "fixture restriction"))
	require.NoError(t, cm.BlacklistKeyAudited(blacklistTwo, "Messages", 0, "sk-a2", "manual", "fixture restriction"))

	restoreOne := auditTestContext("restore-one")
	restored, err := cm.RestoreDisabledKeysAudited(restoreOne, "Messages", 0, []string{"", "sk-b", "sk-b", "unknown"})
	require.NoError(t, err)
	require.Equal(t, []string{"sk-b"}, restored)
	channel = cm.GetConfig().Upstream[0]
	require.Len(t, channel.DisabledAPIKeys, 1)
	require.Equal(t, "sk-a2", channel.DisabledAPIKeys[0].Key)
	require.Equal(t, "account-b", requireAuditCredential(t, channel, "sk-b").QuotaGroup)

	restoreAll := auditTestContext("restore-all")
	count, err := cm.RestoreAllKeysAudited(restoreAll, "Messages", 0)
	require.NoError(t, err)
	require.Equal(t, 2, count)
	reloaded, err := NewConfigManager(cm.configFile, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reloaded.Close()) })
	saved := reloaded.GetConfig()
	require.Len(t, saved.Upstream, 1)
	savedChannel := saved.Upstream[0]
	require.ElementsMatch(t, []string{"sk-a1", "sk-a2", "sk-b", "sk-single"}, savedChannel.APIKeys)
	require.Empty(t, savedChannel.DisabledAPIKeys)
	require.Equal(t, "account-a", requireAuditCredential(t, savedChannel, "sk-a2").QuotaGroup)
	for _, keyConfig := range savedChannel.APIKeyConfigs {
		require.Nil(t, keyConfig.Enabled)
	}

	for _, audit := range []ManagementAuditContext{pause, resume, pauseSingle, blacklistOne, blacklistTwo, restoreOne, restoreAll} {
		event := auditEventFor(t, reloaded, audit.OperationID)
		require.Equal(t, audit.ActorID, event.ActorID)
		require.NotEqual(t, event.BeforeDigest, event.AfterDigest)
	}
	sequence := cm.ManagementAuditSnapshot().NextSequence
	count, err = cm.RestoreAllKeysAudited(auditTestContext("no-op"), "Messages", 0)
	require.NoError(t, err)
	require.Zero(t, count)
	require.Equal(t, sequence, cm.ManagementAuditSnapshot().NextSequence)
}

func TestCredentialManagementAuditScopesModelRestrictions(t *testing.T) {
	const model = "fixture-model"
	cm := newGroupModelTestConfigManager(t)
	cm.CloseWatcher()

	until := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339)
	disableKey := auditTestContext("restrict-key-model")
	require.NoError(t, cm.DisableKeyModelAudited(disableKey, "Messages", 0, " sk-a1 ", " "+model+" ", "manual", "fixture restriction", until))
	channel := cm.GetConfig().Upstream[0]
	require.Len(t, channel.DisabledKeyModels, 1)
	require.Equal(t, until, channel.DisabledKeyModels[0].RecoverAt)
	require.True(t, channel.IsKeyModelDisabledNow("sk-a1", model, time.Now()))
	require.False(t, channel.IsKeyModelDisabledNow("sk-a2", model, time.Now()))

	disableGroup := auditTestContext("restrict-group-model")
	group, count, err := cm.DisableGroupModelAudited(disableGroup, "Messages", 0, "sk-a1", model)
	require.NoError(t, err)
	require.Equal(t, "account-a", group)
	require.Equal(t, 2, count)
	channel = cm.GetConfig().Upstream[0]
	require.True(t, channel.IsGroupModelDisabled("sk-a2", "account-a", model))
	require.False(t, channel.IsGroupModelDisabled("sk-b", "account-b", model))

	restoreGroup := auditTestContext("restore-group-model")
	group, count, err = cm.RestoreGroupModelAudited(restoreGroup, "Messages", 0, "sk-a2", "", " "+model+" ")
	require.NoError(t, err)
	require.Equal(t, "account-a", group)
	require.Equal(t, 2, count)
	channel = cm.GetConfig().Upstream[0]
	require.Empty(t, channel.DisabledGroupModels)
	require.True(t, channel.IsKeyModelDisabledNow("sk-a1", model, time.Now()))

	restoreKey := auditTestContext("restore-key-model")
	require.NoError(t, cm.RestoreKeyModelAudited(restoreKey, "Messages", 0, "sk-a1", model))
	require.Empty(t, cm.GetConfig().Upstream[0].DisabledKeyModels)
	for _, audit := range []ManagementAuditContext{disableKey, disableGroup, restoreGroup, restoreKey} {
		require.Equal(t, audit.ActorID, auditEventFor(t, cm, audit.OperationID).ActorID)
	}
}

func requireAuditCredential(t *testing.T, channel UpstreamConfig, key string) APIKeyConfig {
	t.Helper()
	i := slices.IndexFunc(channel.APIKeyConfigs, func(candidate APIKeyConfig) bool { return candidate.Key == key })
	require.GreaterOrEqual(t, i, 0, "missing credential %s", key)
	return channel.APIKeyConfigs[i]
}
