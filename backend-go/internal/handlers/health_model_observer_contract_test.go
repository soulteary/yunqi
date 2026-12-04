package handlers

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
)

func TestHealthAndConfigSaveReportTheActiveSnapshotAndWriteFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	manager, err := config.NewConfigManager(path, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	manager.CloseWatcher()
	require.NoError(t, manager.AddUpstream(config.UpstreamConfig{
		ChannelUID: "fixture-health-channel", BaseURL: "https://health-fixture.invalid", ServiceType: "claude",
		APIKeys: []string{"fixture-private-health-key"},
	}))
	originalVersion, originalBuild, originalCommit := getVersionString(), getBuildTime(), getGitCommit()
	t.Cleanup(func() { SetVersionInfo(originalVersion, originalBuild, originalCommit) })
	SetVersionInfo("fixture-v1", "fixture-build", "fixture-commit")
	env := &config.EnvConfig{Env: "development"}
	app := httpbridge.NewApp()
	app.Get("/health", HealthCheck(env, manager))
	app.Get("/dev", DevInfo(env, manager))
	app.Post("/save", SaveConfigHandler(manager))
	handler := httpbridge.Handler(app)
	res := requestObserverRoute(handler, http.MethodGet, "/health")
	require.Equal(t, http.StatusOK, res.Code)
	var health struct {
		Status, Timestamp, Mode string
		Uptime                  float64
		Version                 map[string]string
		Config                  map[string]int
	}
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &health))
	require.Equal(t, "healthy", health.Status)
	require.Equal(t, env.Env, health.Mode)
	require.Equal(t, map[string]string{"version": "fixture-v1", "buildTime": "fixture-build", "gitCommit": "fixture-commit"}, health.Version)
	require.Equal(t, 1, health.Config["upstreamCount"])
	require.NotContains(t, res.Body.String(), "fixture-private-health-key")
	_, err = time.Parse(time.RFC3339, health.Timestamp)
	require.NoError(t, err)
	require.GreaterOrEqual(t, health.Uptime, float64(0))
	res = requestObserverRoute(handler, http.MethodGet, "/dev")
	require.Equal(t, http.StatusOK, res.Code)
	require.Contains(t, res.Body.String(), `"status":"development"`)
	require.Contains(t, res.Body.String(), "fixture-health-channel")
	res = requestObserverRoute(handler, http.MethodPost, "/save")
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Contains(t, res.Body.String(), `"upstreamCount":1`)

	previous := filepath.Join(filepath.Dir(path), "previous.json")
	require.NoError(t, os.Rename(path, previous))
	require.NoError(t, os.Mkdir(path, 0700))
	res = requestObserverRoute(handler, http.MethodPost, "/save")
	require.Equal(t, http.StatusInternalServerError, res.Code, res.Body.String())
	require.Contains(t, res.Body.String(), `"status":"error"`)
	persisted, err := os.ReadFile(previous)
	require.NoError(t, err)
	require.Contains(t, string(persisted), "fixture-health-channel")
	require.Equal(t, "fixture-health-channel", manager.GetConfig().Upstream[0].ChannelUID)
}

func TestModelStatsHistoryReportsSeparateModelsAndRejectsUnsupportedRanges(t *testing.T) {
	manager := metrics.NewMetricsManager()
	t.Cleanup(manager.Stop)
	const base, key, service = "https://model-history.invalid", "fixture-model-history-key", "claude"
	manager.RecordSuccessWithUsage(base, key, service, "model-one", &types.Usage{InputTokens: 10, OutputTokens: 4})
	manager.RecordFailure(base, key, service, "model-one")
	manager.RecordSuccessWithUsage(base, key, service, "model-two", &types.Usage{InputTokens: 6, OutputTokens: 9})
	app := httpbridge.NewApp()
	app.Get("/models/history", GetModelStatsHistory(manager))
	handler := httpbridge.Handler(app)
	for _, query := range []string{"duration=invalid", "duration=7d"} {
		res := requestObserverRoute(handler, http.MethodGet, "/models/history?"+query)
		require.Equal(t, http.StatusBadRequest, res.Code)
	}
	res := requestObserverRoute(handler, http.MethodGet, "/models/history?duration=6h&interval=10m")
	require.Equal(t, http.StatusOK, res.Code)
	var result struct {
		Models             map[string][]metrics.ModelHistoryDataPoint
		Duration, Interval string
	}
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &result))
	require.Equal(t, "6h", result.Duration)
	require.Equal(t, "10m0s", result.Interval)
	require.Len(t, result.Models, 2)
	for _, row := range []struct {
		model                        string
		requests, successes, in, out int64
	}{{"model-one", 2, 1, 10, 4}, {"model-two", 1, 1, 6, 9}} {
		var aggregate metrics.ModelHistoryDataPoint
		for _, bucket := range result.Models[row.model] {
			aggregate.RequestCount += bucket.RequestCount
			aggregate.SuccessCount += bucket.SuccessCount
			aggregate.InputTokens += bucket.InputTokens
			aggregate.OutputTokens += bucket.OutputTokens
		}
		require.Equal(t, row.requests, aggregate.RequestCount)
		require.Equal(t, row.successes, aggregate.SuccessCount)
		require.Equal(t, row.in, aggregate.InputTokens)
		require.Equal(t, row.out, aggregate.OutputTokens)
	}
}
