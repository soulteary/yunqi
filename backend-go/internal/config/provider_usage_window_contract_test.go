package config

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestKimiKeyRecoveryRequiresEveryReportedWindowToBeAvailable(t *testing.T) {
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	for _, scenario := range []struct {
		name      string
		adjust    func(*KimiCodeUsageSnapshot)
		recovered bool
	}{
		{"all available", func(*KimiCodeUsageSnapshot) {}, true},
		{"seven-day interval still active", func(usage *KimiCodeUsageSnapshot) { usage.CodeSevenDay.ResetTime = future }, false},
		{"reported window has invalid reset", func(usage *KimiCodeUsageSnapshot) { usage.RateLimits[0].Usage.ResetTime = "invalid" }, false},
		{"reported window has no remaining quota", func(usage *KimiCodeUsageSnapshot) { usage.RateLimits[0].Usage.Remaining = 0 }, false},
		{"weekly quota exhausted", func(usage *KimiCodeUsageSnapshot) { usage.WeeklyUsage.Remaining = 0 }, false},
		{"subscription balance used", func(usage *KimiCodeUsageSnapshot) { usage.SubscriptionBalance.AmountUsedRatio = 1 }, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			manager, cleanup := testConfigManager(t)
			t.Cleanup(cleanup)
			manager.CloseWatcher()
			const account, credential, key = "fixture-kimi-account", "fixture-kimi-credential", "fixture-kimi-key"
			seedManagedProvider(manager, account, credential, "kimi", key)
			blacklistTestKey(t, manager, key, "insufficient_quota")
			usage := KimiCodeUsageSnapshot{
				CodeFiveHour:        &KimiCodeRatioWindow{Enabled: true, ResetTime: past, Ratio: 0.2},
				CodeSevenDay:        &KimiCodeRatioWindow{Enabled: true, ResetTime: past, Ratio: 0.3},
				WeeklyUsage:         KimiCodeQuotaWindow{Limit: 100, Remaining: 60},
				RateLimits:          []KimiCodeRateLimit{{WindowSeconds: 600, Usage: KimiCodeQuotaWindow{Limit: 10, Remaining: 4, ResetTime: past}}},
				SubscriptionBalance: &KimiCodeBalance{AmountUsedRatio: 0.5},
			}
			scenario.adjust(&usage)
			require.NoError(t, manager.BindManagedAccountKimiConsole(account, credential, KimiConsoleCredential{
				AccessToken: "fixture-console-token", Usage: usage,
			}))
			TryRestoreDisabledKeysByUsage(manager, account, key, credential)
			require.Equal(t, !scenario.recovered, isTestKeyDisabled(manager, key))
		})
	}
}

func TestCompshareKeyRecoveryKeepsAuthenticationFailuresDisabled(t *testing.T) {
	for _, scenario := range []struct {
		name       string
		reason     string
		weeklyUsed int64
		recovered  bool
	}{
		{"unused quota", "insufficient_balance", 20, true},
		{"only weekly quota exhausted", "insufficient_balance", 50, false},
		{"expired credential with quota", "authentication_error", 20, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			manager, cleanup := testConfigManager(t)
			t.Cleanup(cleanup)
			manager.CloseWatcher()
			const account, credential, key = "fixture-comp-account", "fixture-comp-credential", "fixture-comp-key"
			seedManagedProvider(manager, account, credential, "compshare", key)
			blacklistTestKey(t, manager, key, scenario.reason)
			require.NoError(t, manager.BindManagedAccountCompshareConsole(account, credential, CompshareConsoleCredential{
				Cookie:        "fixture-console-cookie",
				FiveHourUsage: CompsharePlanUsageWindow{},
				WeeklyUsage:   CompsharePlanUsageWindow{Used: scenario.weeklyUsed, Limit: 50},
				MonthlyUsage:  CompsharePlanUsageWindow{Used: 20, Limit: 200},
			}))
			TryRestoreDisabledKeysByUsage(manager, account, key, credential)
			require.Equal(t, !scenario.recovered, isTestKeyDisabled(manager, key))
			if scenario.recovered {
				require.Equal(t, []string{key}, manager.GetConfig().Upstream[0].APIKeys)
			}
		})
	}
}
