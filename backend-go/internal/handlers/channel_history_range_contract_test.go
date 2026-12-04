package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/stretchr/testify/require"
)

func TestChannelHistoryMergesSameKeyAndModelAcrossUpstreamURLs(t *testing.T) {
	const primary, sibling = "https://history-primary.invalid", "https://history-sibling.invalid"
	const key, model, protocol = "fixture-history-roundtrip", "fixture-model-history", "messages"
	manager := newSettingsTestConfigManager(t)
	manager.CloseWatcher()
	require.NoError(t, manager.AddUpstream(config.UpstreamConfig{
		ChannelUID: "fixture-history-channel", ServiceType: "claude", BaseURLs: []string{primary, sibling}, APIKeys: []string{key},
	}))
	store, err := metrics.NewSQLiteStore(&metrics.SQLiteStoreConfig{DBPath: filepath.Join(t.TempDir(), "history.db"), RetentionDays: 366})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	metricManager := metrics.NewMetricsManagerWithPersistence(10, .5, store, protocol)
	t.Cleanup(metricManager.Stop)
	at := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Hour).Add(time.Minute)
	for _, row := range []struct {
		base, key                   string
		input, output, create, read int64
		success                     bool
	}{
		{primary, key, 10, 2, 1, 3, true}, {sibling, key, 20, 3, 2, 4, false},
		{primary, "other-route-key", 999, 999, 999, 999, true},
	} {
		store.AddRecord(metrics.PersistentRecord{
			MetricsKey: metrics.GenerateMetricsIdentityKey(row.base, row.key, "claude"), BaseURL: row.base,
			Timestamp: at, APIType: protocol, KeyMask: "fixture-mask", Model: model, Success: row.success,
			InputTokens: row.input, OutputTokens: row.output, CacheCreationTokens: row.create, CacheReadTokens: row.read,
		})
	}
	app := httpbridge.NewApp()
	app.Get("/channels/:id/history", GetChannelKeyMetricsHistory(metricManager, manager, false))
	res := fetchChannelDashboardRoute(httpbridge.Handler(app), "/channels/0/history?duration=7d&interval=1h")
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	var response ChannelKeyMetricsHistoryResponse
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &response))
	require.EqualValues(t, 2, response.Summary.TotalRequests)
	require.EqualValues(t, 30, response.Summary.TotalInputTokens)
	require.EqualValues(t, 1, response.Summary.TotalFailure)
	require.Len(t, response.Keys, 1)
	require.Equal(t, model, response.Keys[0].Model)
	require.Equal(t, "kh_"+config.ChannelKeyHash(key), response.Keys[0].KeyIdentity)
	require.NotContains(t, res.Body.String(), key)
	require.Len(t, response.Keys[0].DataPoints, 1)
	bucket := response.Keys[0].DataPoints[0]
	require.EqualValues(t, 2, bucket.RequestCount)
	require.EqualValues(t, 30, bucket.InputTokens)
	require.EqualValues(t, 5, bucket.OutputTokens)
	require.EqualValues(t, 3, bucket.CacheCreationInputTokens)
	require.EqualValues(t, 7, bucket.CacheReadInputTokens)
}

func TestChannelHistoryRangesValidateDefaultsAndStorageRequirements(t *testing.T) {
	manager := newSettingsTestConfigManager(t)
	manager.CloseWatcher()
	for _, route := range []config.UpstreamConfig{
		{ChannelUID: "fixture-chat", ServiceType: "openai", BaseURL: "https://history-chat.invalid"},
		{ChannelUID: "fixture-vectors", ServiceType: "openai", BaseURL: "https://history-vectors.invalid"},
	} {
		if route.ChannelUID == "fixture-chat" {
			require.NoError(t, manager.AddChatUpstream(route))
		} else {
			require.NoError(t, manager.AddVectorsUpstream(route))
		}
	}
	metricManager := metrics.NewMetricsManager()
	t.Cleanup(metricManager.Stop)
	app := httpbridge.NewApp()
	app.Get("/chat/history", GetChatChannelMetricsHistory(metricManager, manager))
	app.Get("/chat/:id/keys", GetChatChannelKeyMetricsHistory(metricManager, manager))
	app.Get("/vectors/metrics", GetVectorsChannelMetrics(metricManager, manager))
	app.Get("/vectors/history", GetVectorsChannelMetricsHistory(metricManager, manager))
	app.Get("/vectors/:id/keys", GetVectorsChannelKeyMetricsHistory(metricManager, manager))
	handler := httpbridge.Handler(app)
	for _, tt := range []struct {
		path   string
		status int
		marker string
	}{
		{"/chat/history?duration=invalid", http.StatusOK, `"intervalSeconds":900`},
		{"/chat/history?duration=1h", http.StatusOK, `"intervalSeconds":60`},
		{"/chat/history?duration=400d", http.StatusBadRequest, "SQLite"},
		{"/chat/0/keys?duration=invalid", http.StatusOK, `"intervalSeconds":300`},
		{"/chat/0/keys?duration=7d", http.StatusBadRequest, "SQLite"},
		{"/vectors/metrics", http.StatusOK, "history-vectors"},
		{"/vectors/history?duration=1h", http.StatusOK, `"intervalSeconds":60`},
		{"/vectors/0/keys?duration=6h", http.StatusOK, `"intervalSeconds":300`},
	} {
		t.Run(tt.path, func(t *testing.T) {
			res := fetchChannelDashboardRoute(handler, tt.path)
			require.Equal(t, tt.status, res.Code, res.Body.String())
			require.Contains(t, res.Body.String(), tt.marker)
		})
	}
	for _, invalid := range []string{"xd", "0d", "-1d"} {
		_, err := parseExtendedDuration(invalid)
		require.Error(t, err)
	}
	before := time.Now()
	elapsed, err := parseExtendedDuration("thisyear")
	require.NoError(t, err)
	yearStart := time.Date(before.Year(), 1, 1, 0, 0, 0, 0, before.Location())
	require.InDelta(t, max(time.Minute, before.Sub(yearStart)).Seconds(), elapsed.Seconds(), 2)
	for _, interval := range []struct {
		days int
		want time.Duration
	}{
		{30, 4 * time.Hour}, {90, 12 * time.Hour}, {180, 24 * time.Hour}, {366, 48 * time.Hour},
	} {
		require.Equal(t, interval.want, selectIntervalForDuration("", time.Duration(interval.days)*24*time.Hour))
	}
}

func fetchChannelDashboardRoute(handler http.Handler, path string) *httptest.ResponseRecorder {
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
	return res
}
