package responses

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

func TestResponsesCatalogReportsEgressFailureBeforeProviderRequest(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("invalid egress policy reached the provider")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(provider.Close)
	app := newCatalogFixtureApp(t, []config.UpstreamConfig{{BaseURL: provider.URL, ServiceType: "responses"}})
	got := performCatalogFixtureRequest(app, "0", `{"key":"fixture-key","outboundNetwork":{"proxyMode":"proxy"}}`)
	require.Equal(t, http.StatusServiceUnavailable, got.Code, got.Body.String())
	assert.Contains(t, got.Body.String(), "network_egress_unavailable")
}

func TestResponsesCatalogUsesBuiltInPlanWithoutAControlPlaneKey(t *testing.T) {
	app := newCatalogFixtureApp(t, []config.UpstreamConfig{{
		BaseURL: "https://ark.cn-beijing.volces.com/api/coding/v3", ServiceType: "responses",
	}})
	got := performCatalogFixtureRequest(app, "0", `{"key":"fixture-key"}`)
	require.Equal(t, http.StatusOK, got.Code, got.Body.String())
	var response struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		StatusCode int `json:"statusCode"`
	}
	require.NoError(t, json.Unmarshal(got.Body.Bytes(), &response))
	assert.Equal(t, http.StatusOK, response.StatusCode)
	ids := make([]string, len(response.Data))
	for i, model := range response.Data {
		ids[i] = model.ID
	}
	assert.Equal(t, config.VolcengineCodingPlanModelIDs(), ids)
}

func TestResponsesManagementRejectsInvalidChangesAndRestoresAReplacementKey(t *testing.T) {
	const baseURL, nextKey = "https://provider.example.test/v1", "fixture-next"
	cfg := setupResponsesConfigManager(t, []config.UpstreamConfig{{
		Name: "fixture", BaseURL: baseURL, APIKeys: []string{"fixture-previous"}, ServiceType: "responses", Status: "suspended",
	}})
	mm := metrics.NewMetricsManager()
	t.Cleanup(mm.Stop)
	sch := scheduler.NewChannelScheduler(cfg, nil, mm, nil, nil, nil, nil, nil)
	t.Cleanup(sch.GetVectorsMetricsManager().Stop)
	t.Cleanup(sch.Stop)
	for range 5 {
		mm.RecordFailure(baseURL, nextKey, "responses", "")
	}
	require.Equal(t, metrics.CircuitStateOpen, mm.GetKeyCircuitState(baseURL, nextKey, "responses"))

	app := httpbridge.NewApp()
	app.Post("/api/responses/channels", AddUpstream(cfg))
	app.Put("/api/responses/channels/:id", UpdateUpstream(cfg, sch))
	for _, tc := range []struct {
		method, path, body string
		wantStatus         int
	}{
		{http.MethodPost, "/api/responses/channels", `{"baseUrl":"https://other.example.test","serviceType":"responses","outboundNetwork":{"proxyMode":"proxy"}}`, http.StatusInternalServerError},
		{http.MethodPut, "/api/responses/channels/0", `{"name":"bad change","outboundNetwork":{"proxyMode":"proxy"}}`, http.StatusInternalServerError},
		{http.MethodPut, "/api/responses/channels/0", `{"apiKeys":["fixture-next"]}`, http.StatusOK},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		got := httptest.NewRecorder()
		httpbridge.Handler(app).ServeHTTP(got, req)
		require.Equal(t, tc.wantStatus, got.Code, got.Body.String())
		view := cfg.GetConfig().ResponsesUpstream
		require.Len(t, view, 1)
		assert.Nil(t, view[0].OutboundNetwork)
		if tc.wantStatus != http.StatusOK {
			assert.Equal(t, []string{"fixture-previous"}, view[0].APIKeys)
		}
	}
	channel := cfg.GetConfig().ResponsesUpstream[0]
	assert.Equal(t, "suspended", channel.Status)
	assert.Equal(t, []string{nextKey}, channel.APIKeys)
	assert.Equal(t, metrics.CircuitStateClosed, mm.GetKeyCircuitState(baseURL, nextKey, "responses"))
	assert.EqualValues(t, 5, mm.GetAllTimeWindowStatsForKey(baseURL, nextKey, "responses")["1h"].FailureCount)
}
