package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

func TestMetricsHistoryCombinesSQLiteBucketsWithoutMixingChannelKeys(t *testing.T) {
	const baseURL = "https://metrics.example.test"
	const activeKey = "fixture-active-key"
	const spareKey = "fixture-spare-key"
	const otherKey = "fixture-neighbor-key"
	const retiredKey = "fixture-retired-key"
	const model = "claude-opus-4-8"
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	blob, err := json.Marshal(config.Config{ResponsesUpstream: []config.UpstreamConfig{
		{BaseURL: baseURL, ServiceType: "responses", APIKeys: []string{activeKey, spareKey}, HistoricalAPIKeys: []string{retiredKey}},
		{BaseURL: baseURL, ServiceType: "openai", APIKeys: []string{otherKey}},
	}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(cfgPath, blob, 0o600))
	cfg, err := config.NewConfigManager(cfgPath, filepath.Join(dir, "backups"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cfg.Close()) })

	store, err := metrics.NewSQLiteStore(&metrics.SQLiteStoreConfig{DBPath: filepath.Join(dir, "history.sqlite"), RetentionDays: 14})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	manager := metrics.NewMetricsManagerWithPersistence(100, 0.5, store, "responses")
	t.Cleanup(manager.Stop)

	past := time.Now().Add(-36 * time.Hour).Truncate(time.Hour)
	for _, sample := range []struct {
		key, service, apiType string
		at                    time.Time
		success               bool
		input                 int64
	}{
		{activeKey, "responses", "responses", past, true, 50},
		{activeKey, "responses", "responses", past.Add(time.Minute), false, 20},
		{activeKey, "responses", "responses", past.Add(time.Hour), true, 10},
		{retiredKey, "responses", "responses", past, true, 40},
		{otherKey, "openai", "responses", past, true, 200},
		{otherKey, "openai", "chat", past, true, 1000},
	} {
		store.AddRecord(metrics.PersistentRecord{
			MetricsKey: metrics.GenerateMetricsIdentityKey(baseURL, sample.key, sample.service),
			BaseURL:    baseURL, KeyMask: "test", Timestamp: sample.at,
			Success: sample.success, APIType: sample.apiType, Model: model,
			InputTokens: sample.input, OutputTokens: 2,
		})
	}

	app := httpbridge.NewApp()
	app.Get("/api/responses/global/stats/history", GetGlobalStatsHistory(manager))
	app.Get("/api/responses/channels/metrics/history", GetChannelMetricsHistory(manager, cfg, true))
	app.Get("/api/responses/channels/:id/keys/metrics/history", GetChannelKeyMetricsHistory(manager, cfg, true))
	handler := httpbridge.Handler(app)
	call := func(path string, status int) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/responses"+path, nil))
		require.Equalf(t, status, w.Code, "%s: %s", path, w.Body.String())
		return w.Body.Bytes()
	}

	var global metrics.GlobalStatsHistoryResponse
	require.NoError(t, json.Unmarshal(call("/global/stats/history?duration=7d&interval=1h", http.StatusOK), &global))
	require.EqualValues(t, 5, global.Summary.TotalRequests)
	require.EqualValues(t, 1, global.Summary.TotalFailure)
	require.EqualValues(t, 320, global.Summary.TotalInputTokens)
	require.EqualValues(t, 3600, global.Summary.IntervalSeconds)
	require.Len(t, global.DataPoints, 2)
	require.Len(t, global.ModelDataPoints[model], 2)
	require.Positive(t, global.Summary.TotalCostUSD)
	var globalRecent metrics.GlobalStatsHistoryResponse
	require.NoError(t, json.Unmarshal(call("/global/stats/history?duration=nonsense", http.StatusOK), &globalRecent))
	require.Zero(t, globalRecent.Summary.TotalRequests)

	var channels []MetricsHistoryResponse
	require.NoError(t, json.Unmarshal(call("/channels/metrics/history?duration=7d&interval=1h", http.StatusOK), &channels))
	require.Len(t, channels, 2)
	require.GreaterOrEqual(t, len(channels[0].DataPoints), 160)
	require.EqualValues(t, 4, channels[0].Summary.TotalRequests)
	require.EqualValues(t, 120, channels[0].Summary.TotalInputTokens)
	require.EqualValues(t, 1, channels[1].Summary.TotalRequests)
	require.EqualValues(t, 200, channels[1].Summary.TotalInputTokens)
	call("/channels/metrics/history?duration=nonsense", http.StatusBadRequest)

	keysBody := call("/channels/0/keys/metrics/history?duration=7d&interval=1h", http.StatusOK)
	var keys ChannelKeyMetricsHistoryResponse
	require.NoError(t, json.Unmarshal(keysBody, &keys))
	require.EqualValues(t, 4, keys.Summary.TotalRequests)
	require.Positive(t, keys.Summary.TotalCostUSD)
	require.NotContains(t, string(keysBody), otherKey)
	var foundActive bool
	for _, row := range keys.Keys {
		if row.KeyIdentity == "kh_"+config.ChannelKeyHash(activeKey) && row.Model == model {
			foundActive = true
			require.Len(t, row.DataPoints, 2)
			require.EqualValues(t, 2, row.DataPoints[0].RequestCount)
			require.EqualValues(t, 1, row.DataPoints[0].FailureCount)
			require.EqualValues(t, 70, row.DataPoints[0].InputTokens)
			require.True(t, row.DataPoints[0].Timestamp.Before(row.DataPoints[1].Timestamp))
		}
	}
	require.True(t, foundActive)
	call("/channels/bad/keys/metrics/history", http.StatusBadRequest)
	call("/channels/99/keys/metrics/history", http.StatusBadRequest)
	call("/channels/0/keys/metrics/history?duration=nonsense", http.StatusBadRequest)

	manager.RecordSuccessWithUsage(baseURL, activeKey, "responses", model, &types.Usage{InputTokens: 25, OutputTokens: 3})
	var recent ChannelKeyMetricsHistoryResponse
	require.NoError(t, json.Unmarshal(call("/channels/0/keys/metrics/history?duration=today", http.StatusOK), &recent))
	require.EqualValues(t, 1, recent.Summary.TotalRequests)
	require.EqualValues(t, 25, recent.Summary.TotalInputTokens)
}

func TestGlobalHistoryRejectsLongRangeWithoutPersistentStorage(t *testing.T) {
	manager := metrics.NewMetricsManager()
	t.Cleanup(manager.Stop)
	app := httpbridge.NewApp()
	app.Get("/history", GetGlobalStatsHistory(manager))
	w := httptest.NewRecorder()
	httpbridge.Handler(app).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/history?duration=7d", nil))
	require.Equal(t, http.StatusBadRequest, w.Code)
}
