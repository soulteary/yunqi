package alpha

import (
	"net/http"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/stretchr/testify/require"
)

func TestAlphaNonretryableFailureRemainsIsolatedFromInferenceHealth(t *testing.T) {
	const path = "/v1/alpha/notes/v2/write_file"
	upstream := newCaptureServer(t, http.StatusBadRequest, `{"code":"invalid_request"}`)
	backup := newCaptureServer(t, http.StatusOK, `{"written":true}`)
	router, sch := newAlphaTestRouter(t, []config.UpstreamConfig{
		{Name: "first", BaseURL: upstream.URL, APIKeys: []string{"fixture-primary"}, ServiceType: "responses", Status: "active", Priority: 1},
		{Name: "second", BaseURL: backup.URL, APIKeys: []string{"fixture-backup"}, ServiceType: "responses", Status: "active", Priority: 2},
	})
	response := performAlphaRequest(t, router, path, `{"session_id":"fixture-session","path":"fixture.txt"}`, nil)
	require.Equal(t, http.StatusBadRequest, response.Code)
	require.JSONEq(t, `{"code":"invalid_request"}`, response.Body.String())
	require.Equal(t, 1, upstream.requestCount())
	require.Zero(t, backup.requestCount())

	responseMetrics := sch.GetResponsesMetricsManager()
	require.Nil(t, responseMetrics.GetKeyMetrics(upstream.URL, "fixture-primary", "responses"))
	alphaKey := metrics.GenerateMetricsIdentityKey(upstream.URL, "fixture-primary", alphaMetricsServiceType)
	logs := sch.GetChannelLogStore("responses").Get(alphaKey)
	require.Len(t, logs, 1)
	require.Equal(t, http.StatusBadRequest, logs[0].StatusCode)
}

func TestAlphaOversizedRequestDoesNotReachUpstream(t *testing.T) {
	upstream := newCaptureServer(t, http.StatusOK, `{"ok":true}`)
	router, _ := newAlphaTestRouter(t, []config.UpstreamConfig{
		{Name: "primary", BaseURL: upstream.URL, APIKeys: []string{"fixture"}, ServiceType: "responses", Status: "active"},
	})
	response := performAlphaRequest(t, router, "/v1/alpha/notes/v2/write_file", `{"content":"`+strings.Repeat("x", 1024*1024)+`"}`, nil)
	require.Equal(t, http.StatusRequestEntityTooLarge, response.Code)
	require.Zero(t, upstream.requestCount())
}

func TestAlphaUnavailableLocalResponsesChannelProducesServiceUnavailable(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		upstreams []config.UpstreamConfig
	}{
		{"no configured channel", nil},
		{"configured without credentials", []config.UpstreamConfig{
			{Name: "missing", BaseURL: "https://fixture.invalid", ServiceType: "responses", Status: "active"},
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			router, _ := newAlphaTestRouter(t, scenario.upstreams)
			response := performAlphaRequest(t, router, "/v1/alpha/history/v2/list_items", `{"session_id":"fixture-session"}`, nil)
			require.Equal(t, http.StatusServiceUnavailable, response.Code)
			require.Contains(t, response.Body.String(), "\"error\"")
		})
	}

	closed := newCaptureServer(t, http.StatusOK, `{"ok":true}`)
	closed.Close()
	router, _ := newAlphaTestRouter(t, []config.UpstreamConfig{
		{Name: "disconnected", BaseURL: closed.URL, APIKeys: []string{"fixture"}, ServiceType: "responses", Status: "active"},
	})
	response := performAlphaRequest(t, router, "/v1/alpha/history/v2/list_items", `{"session_id":"fixture-session"}`, nil)
	require.Equal(t, http.StatusServiceUnavailable, response.Code)
	require.Contains(t, response.Body.String(), "unavailable")
}

func TestAlphaExhaustedFailoverPreservesTheLastProviderError(t *testing.T) {
	missing := newCaptureServer(t, http.StatusNotFound, `{"error":"unknown operation"}`)
	full := newCaptureServer(t, http.StatusTooManyRequests, `{"error":"limit reached"}`)
	router, _ := newAlphaTestRouter(t, []config.UpstreamConfig{
		{Name: "first", BaseURL: missing.URL, APIKeys: []string{"fixture-missing"}, ServiceType: "responses", Status: "active", Priority: 1},
		{Name: "next", BaseURL: full.URL, APIKeys: []string{"fixture-quota"}, ServiceType: "responses", Status: "active", Priority: 2},
	})
	request := performAlphaRequest(t, router, "/v1/alpha/history/v2/list_items", `{}`, map[string]string{"Content-Type": ""})
	require.Equal(t, http.StatusTooManyRequests, request.Code)
	require.JSONEq(t, `{"error":"limit reached"}`, request.Body.String())
	require.Equal(t, 1, missing.requestCount())
	require.Equal(t, 1, full.requestCount())
	require.Equal(t, "application/json", full.last().header.Get("Content-Type"))
}

func TestAlphaOperationAndSessionExtractionTolerateIncompleteInputs(t *testing.T) {
	for _, input := range []string{"", "not-json", `{}`, `{"session_id":42}`} {
		require.Empty(t, extractAlphaSessionID([]byte(input)))
	}
	require.Equal(t, "alpha", extractAlphaOperation(""))
	require.Equal(t, "alpha", extractAlphaOperation("/v1/alpha/"))
	require.Equal(t, "history", extractAlphaOperation("/fixture/v1/alpha/history/v2/read_item"))
	require.Equal(t, "notes", extractAlphaOperation("/v1/alpha/notes"))
}
