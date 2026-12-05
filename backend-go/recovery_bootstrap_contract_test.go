package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestApplicationScheduledRecoveryCatchesUpThenRestoresDueKeys(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()
		formatTime := func(at time.Time) string { return at.Format(time.RFC3339) }
		cfg := config.Config{Upstream: []config.UpstreamConfig{{
			ChannelUID: "fixture-recovery-channel", ServiceType: "claude", Status: "suspended", BaseURL: "http://127.0.0.1:1/fixture",
			DisabledAPIKeys: []config.DisabledKeyInfo{
				{Key: "fixture-due-on-startup", Reason: "insufficient_balance", DisabledAt: formatTime(now.Add(-2 * time.Hour)), RecoverAt: formatTime(now.Add(-time.Minute))},
				{Key: "fixture-missed-slot", Reason: "insufficient_balance", DisabledAt: formatTime(now.Add(-14 * time.Hour))},
				{Key: "fixture-due-on-fallback", Reason: "insufficient_balance", DisabledAt: formatTime(now.Add(-time.Hour)), RecoverAt: formatTime(now.Add(40 * time.Second))},
				{Key: "fixture-permanent-auth-failure", Reason: "authentication_error", DisabledAt: formatTime(now.Add(-time.Hour)), RecoverAt: formatTime(now.Add(-time.Second))},
			},
		}}}
		root := t.TempDir()
		app := newApplicationRecoveryFixture(t, root, cfg)
		path := filepath.Join(root, "scheduled.json")
		app.paths.ScheduledRecoveryStatePath = path
		require.NoError(t, saveScheduledRecoveryLastCheck(path, now.Add(-12*time.Hour)))
		app.startScheduledRecovery()
		defer func() { close(app.scheduledRecoveryStop); synctest.Wait() }()
		synctest.Wait()
		startup := app.cfgManager.GetConfig().Upstream[0]
		require.ElementsMatch(t, []string{"fixture-due-on-startup", "fixture-missed-slot"}, startup.APIKeys)
		require.Len(t, startup.DisabledAPIKeys, 2)
		checkpoint, err := loadScheduledRecoveryLastCheck(path)
		require.NoError(t, err)
		require.Equal(t, now, checkpoint)

		time.Sleep(time.Minute)
		synctest.Wait()
		fallback := app.cfgManager.GetConfig().Upstream[0]
		require.ElementsMatch(t, []string{"fixture-due-on-startup", "fixture-missed-slot", "fixture-due-on-fallback"}, fallback.APIKeys)
		require.Len(t, fallback.DisabledAPIKeys, 1)
		require.Equal(t, "fixture-permanent-auth-failure", fallback.DisabledAPIKeys[0].Key)
		checkpoint, err = loadScheduledRecoveryLastCheck(path)
		require.NoError(t, err)
		require.Equal(t, now.Add(time.Minute), checkpoint)
	})
}

func TestApplicationRecoveryReplacesMalformedCheckpointWithoutRestoringCredentials(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()
		root := t.TempDir()
		app := newApplicationRecoveryFixture(t, root, config.Config{})
		path := filepath.Join(root, "scheduled.json")
		app.paths.ScheduledRecoveryStatePath = path
		require.NoError(t, os.WriteFile(path, []byte(`{"lastCheckUtc":"bad-time"}`), 0600))
		app.startScheduledRecovery()
		defer func() { close(app.scheduledRecoveryStop); synctest.Wait() }()
		synctest.Wait()
		last, err := loadScheduledRecoveryLastCheck(path)
		require.NoError(t, err)
		require.Equal(t, now, last)
		require.Empty(t, app.cfgManager.GetConfig().Upstream)
	})
}

func newApplicationRecoveryFixture(t *testing.T, root string, state config.Config) *application {
	t.Helper()
	data, err := json.Marshal(state)
	require.NoError(t, err)
	path := filepath.Join(root, "config.json")
	require.NoError(t, os.WriteFile(path, data, 0600))
	cfgManager, err := config.NewConfigManager(path, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cfgManager.Close()) })
	cfgManager.CloseWatcher()
	a := &application{cfgManager: cfgManager, envCfg: &config.EnvConfig{MetricsWindowSize: 20, MetricsFailureThreshold: 0.7}}
	a.initMetrics()
	a.initRateLimits()
	a.channelScheduler = scheduler.NewChannelScheduler(cfgManager, a.messagesMetricsManager, a.responsesMetricsManager, a.geminiMetricsManager, a.chatMetricsManager, a.imagesMetricsManager, a.traceAffinityManager, nil)
	a.channelScheduler.SetRateLimitManager(a.rateLimitManager)
	t.Cleanup(a.channelScheduler.GetMetricsManagerForRoute(scheduler.ChannelRouteRef{Kind: string(scheduler.ChannelKindVectors)}).Stop)
	t.Cleanup(a.traceAffinityManager.Stop)
	for _, manager := range []*metrics.MetricsManager{a.messagesMetricsManager, a.responsesMetricsManager, a.geminiMetricsManager, a.chatMetricsManager, a.imagesMetricsManager, a.vectorsMetricsManager} {
		t.Cleanup(manager.Stop)
	}
	t.Cleanup(a.rateLimitManager.Stop)
	return a
}
