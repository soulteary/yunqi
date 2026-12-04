package messages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChannelUpdateMovesHistoricalLogNamesOnlyAfterValidation(t *testing.T) {
	const oldURL, newURL, key = "https://before.example.test", "https://after.example.test", "fixture-key"
	manager := setupTestConfigManager(t, []config.UpstreamConfig{{
		Name: "fixture-before", BaseURL: oldURL, ServiceType: "claude", APIKeys: []string{key},
	}})
	usage := metrics.NewMetricsManager()
	t.Cleanup(usage.Stop)
	sch := scheduler.NewChannelScheduler(manager, usage, nil, nil, nil, nil, nil, nil)
	t.Cleanup(sch.GetVectorsMetricsManager().Stop)
	t.Cleanup(sch.Stop)

	before := manager.GetConfig().Upstream[0]
	store := sch.GetChannelLogStore(scheduler.ChannelKindMessages)
	logKey := metrics.GenerateMetricsIdentityKey(oldURL, key, "claude")
	store.Record(logKey, &metrics.ChannelLog{RequestID: "fixture-request", ChannelName: before.Name, BaseURL: oldURL})

	app := httpbridge.NewApp()
	app.Put("/api/messages/channels/:id", UpdateUpstream(manager, sch))
	for _, tc := range []struct {
		name, body string
		status     int
		wantURL    string
	}{
		{name: "reject invalid network", body: `{"baseUrl":"` + newURL + `","outboundNetwork":{"proxyMode":"proxy"}}`, status: http.StatusInternalServerError, wantURL: oldURL},
		{name: "rename after valid change", body: `{"baseUrl":"` + newURL + `"}`, status: http.StatusOK, wantURL: newURL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPut, "/api/messages/channels/0", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			got := httptest.NewRecorder()
			httpbridge.Handler(app).ServeHTTP(got, req)
			require.Equal(t, tc.status, got.Code, got.Body.String())
			channel := manager.GetConfig().Upstream[0]
			assert.Equal(t, tc.wantURL, channel.BaseURL)
			if tc.status == http.StatusOK {
				assert.NotEqual(t, before.Name, channel.Name)
			} else {
				assert.Equal(t, before.Name, channel.Name)
			}
			history := store.Get(logKey)
			require.Len(t, history, 1)
			assert.Equal(t, channel.Name, history[0].ChannelName)
			assert.Equal(t, oldURL, history[0].BaseURL)
		})
	}
}

func TestMessagesPingAdminProbesEveryConfiguredChannelWithHEAD(t *testing.T) {
	newEndpoint := func(status int) string {
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodHead, r.Method)
			assert.Empty(t, r.Header.Get("Authorization"))
			w.WriteHeader(status)
		}))
		t.Cleanup(provider.Close)
		return provider.URL
	}
	manager := setupTestConfigManager(t, []config.UpstreamConfig{
		{Name: "fixture-ready", BaseURL: newEndpoint(http.StatusNoContent), APIKeys: []string{"fixture-ready-key"}},
		{Name: "fixture-unavailable", BaseURL: newEndpoint(http.StatusServiceUnavailable), APIKeys: []string{"fixture-unavailable-key"}},
	})
	app := httpbridge.NewApp()
	app.Get("/api/messages/ping", PingAllChannels(manager))
	app.Get("/api/messages/channels/:id/ping", PingChannel(manager))
	single := httptest.NewRecorder()
	httpbridge.Handler(app).ServeHTTP(single, httptest.NewRequest(http.MethodGet, "/api/messages/channels/0/ping", nil))
	require.Equal(t, http.StatusOK, single.Code)
	var ping struct {
		Success bool `json:"success"`
		Status  int  `json:"statusCode"`
	}
	require.NoError(t, json.Unmarshal(single.Body.Bytes(), &ping))
	assert.True(t, ping.Success)
	assert.Equal(t, http.StatusNoContent, ping.Status)

	all := httptest.NewRecorder()
	httpbridge.Handler(app).ServeHTTP(all, httptest.NewRequest(http.MethodGet, "/api/messages/ping", nil))
	require.Equal(t, http.StatusOK, all.Code)
	var results []struct {
		ID      int  `json:"id"`
		Success bool `json:"success"`
		Status  int  `json:"statusCode"`
	}
	require.NoError(t, json.Unmarshal(all.Body.Bytes(), &results))
	require.Len(t, results, 2)
	statuses := make(map[int]int, len(results))
	for _, result := range results {
		statuses[result.ID] = result.Status
		assert.Equal(t, result.Status == http.StatusNoContent, result.Success)
	}
	assert.Equal(t, map[int]int{0: http.StatusNoContent, 1: http.StatusServiceUnavailable}, statuses)
}
