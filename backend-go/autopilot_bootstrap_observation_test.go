package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/quota"
	"github.com/soulteary/yunqi/internal/ratelimit"
	"github.com/stretchr/testify/require"
)

func TestAutopilotBootstrapLearnsQuotaAndReloadsDiscoveryLimits(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	setLimit := func(limit int) {
		t.Helper()
		body, err := json.Marshal(config.Config{
			AutopilotRouting: config.AutopilotRoutingConfig{
				RateLimitDiscovery: config.RateLimitDiscoveryConfig{
					MinRpm: 6, MaxAutoRpm: limit, MaxAutoConcurrent: 4,
					ConfidenceThreshold: 0.75, IncreaseIntervalMinutes: 2, IncreaseStepPercent: 12,
				},
			},
		})
		require.NoError(t, err)
		replacement := configPath + ".new"
		require.NoError(t, os.WriteFile(replacement, body, 0600))
		require.NoError(t, os.Rename(replacement, configPath))
	}
	setLimit(45)
	cfg, err := config.NewConfigManager(configPath, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cfg.Close()) })
	previousSignal := ratelimit.UpstreamSignalCallback
	t.Cleanup(func() {
		ratelimit.SetUpstreamSignalCallback(previousSignal)
		common.SetPostSuccessfulProxyHook(nil)
		autopilot.SetSharedProfileStore(nil)
	})

	chatMetrics := metrics.NewMetricsManagerWithConfig(20, 0.7)
	t.Cleanup(chatMetrics.Stop)
	app := &application{
		cfgManager:         cfg,
		envCfg:             &config.EnvConfig{QuietPollingLogs: true},
		paths:              runtimePaths{AutopilotDBPath: filepath.Join(dir, "autopilot.db")},
		chatMetricsManager: chatMetrics,
	}
	app.initAutopilot()
	manager := app.autopilotManager
	require.NotNil(t, manager)
	t.Cleanup(func() {
		cfg.CloseWatcher()
		require.NoError(t, manager.Close())
	})
	require.Same(t, manager.ProfileStore().DB(), app.autopilotDB)
	require.NotNil(t, manager.TraceStore())
	require.NotNil(t, manager.ABTestStore())
	require.NotNil(t, manager.ABTestSampler())
	require.Same(t, app.quotaManager, manager.SmartRouter().QuotaManager())

	headers := http.Header{}
	headers.Set("X-Ratelimit-Limit-Requests", "90")
	headers.Set("X-Ratelimit-Remaining-Requests", "15")
	headers.Set("X-Ratelimit-Reset-Requests", "1m")
	observe := func(endpoint string) int {
		ratelimit.NotifySignal("fixture-channel", endpoint, "fixture-metrics", "Chat", "fixture-name", false, 10, headers, http.StatusOK, "")
		state := manager.RateLimitDiscoverer().GetState(endpoint)
		if state == nil {
			return 0
		}
		return state.EstimatedRPM
	}
	require.Equal(t, 45, observe("fixture-original-endpoint"))
	state := app.quotaManager.GetChannelState("fixture-channel")
	require.NotNil(t, state)
	requests := state.Values[quota.DimRequests]
	require.Equal(t, quota.SourceResponseHeaders, requests.Source)
	require.NotNil(t, requests.Remaining)
	require.EqualValues(t, 15, *requests.Remaining)

	setLimit(25)
	require.Eventually(t, func() bool {
		return observe("fixture-reloaded-endpoint") == 25
	}, 5*time.Second, 20*time.Millisecond)
	require.Equal(t, 25, observe("fixture-new-endpoint"))
}

func TestAutopilotBootstrapLeavesProfilesUnavailableForInvalidStoragePath(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-directory")
	require.NoError(t, os.WriteFile(file, []byte("fixture"), 0600))
	app := &application{paths: runtimePaths{AutopilotDBPath: filepath.Join(file, "profiles.db")}}
	app.initAutopilot()
	require.Nil(t, app.autopilotManager)
	require.Nil(t, app.autopilotDB)
	require.Nil(t, app.quotaManager)
}
