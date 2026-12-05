package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/healthcheck"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestHealthCheckBootstrapRecordsProviderFailureAndDisablesRejectedCredential(t *testing.T) {
	const authKey = "fixture-health-auth-rejected-key"
	const failureKey = "fixture-health-provider-failure-key"
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/rejected/v1/models":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"code":"invalid_api_key","message":"Incorrect API key provided"}}`)
		case "/offline/v1/models":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"error":"fixture temporarily offline"}`)
		default:
			t.Errorf("unexpected probe path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(provider.Close)
	verifyRealCall := false
	cfg := config.Config{
		HealthCheck:     &config.GlobalHealthCheckConfig{VerifyRealCall: &verifyRealCall, TimeoutMs: 2000},
		Upstream:        []config.UpstreamConfig{{ChannelUID: "fixture-health-rejected", BaseURL: provider.URL + "/rejected", ServiceType: "claude", APIKeys: []string{authKey}, Status: "active"}},
		VectorsUpstream: []config.UpstreamConfig{{ChannelUID: "fixture-health-offline", BaseURL: provider.URL + "/offline", ServiceType: "openai", APIKeys: []string{failureKey}, Status: "active"}},
	}
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	data, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(configPath, data, 0600))
	manager, err := config.NewConfigManager(configPath, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	manager.CloseWatcher()
	a := &application{cfgManager: manager, paths: runtimePaths{MetricsDBPath: filepath.Join(dir, "metrics.sqlite")}, envCfg: &config.EnvConfig{MetricsPersistenceEnabled: true, MetricsRetentionDays: 3, MetricsWindowSize: 20, MetricsFailureThreshold: 0.7}}
	a.initMetrics()
	require.NotNil(t, a.metricsStore)
	t.Cleanup(func() { require.NoError(t, a.metricsStore.Close()) })
	for _, item := range []*metrics.MetricsManager{a.messagesMetricsManager, a.responsesMetricsManager, a.geminiMetricsManager, a.chatMetricsManager, a.imagesMetricsManager, a.vectorsMetricsManager} {
		t.Cleanup(item.Stop)
	}
	t.Cleanup(a.traceAffinityManager.Stop)
	a.initRateLimits()
	t.Cleanup(a.rateLimitManager.Stop)
	a.initScheduler()
	a.startHealthChecks()
	t.Cleanup(a.healthCheckManager.Stop)

	require.Eventually(t, func() bool {
		auth, authErr := a.metricsStore.GetKeyHealthForChannel("messages", "fixture-health-rejected")
		failed, failedErr := a.metricsStore.GetKeyHealthForChannel("vectors", "fixture-health-offline")
		return authErr == nil && failedErr == nil && len(auth) == 1 && len(failed) == 1 && auth[0].LastStatus == healthcheck.StatusAuthFailed && failed[0].LastStatus == healthcheck.StatusError
	}, 5*time.Second, 10*time.Millisecond)
	after := manager.GetConfig()
	require.Empty(t, after.Upstream[0].APIKeys)
	require.Len(t, after.Upstream[0].DisabledAPIKeys, 1)
	require.Equal(t, authKey, after.Upstream[0].DisabledAPIKeys[0].Key)
	require.Equal(t, []string{failureKey}, after.VectorsUpstream[0].APIKeys)
	vectors := after.VectorsUpstream[0]
	metric := metrics.GenerateMetricsIdentityKey(vectors.BaseURL, failureKey, scheduler.NormalizedMetricsServiceType(scheduler.ChannelKindVectors, vectors.ServiceType))
	logs := a.channelScheduler.GetChannelLogStore(scheduler.ChannelKindVectors).Get(metric)
	require.NotEmpty(t, logs)
	require.Equal(t, metrics.RequestSourceHealthCheck, logs[0].RequestSource)
	require.Equal(t, vectors.Name, logs[0].ChannelName)
	require.False(t, logs[0].Success)
	require.NotContains(t, logs[0].KeyMask, failureKey)
}
