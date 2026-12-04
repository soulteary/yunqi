package common

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSingleEndpointProbeReturnsStatusAndBuildErrors(t *testing.T) {
	server := newProbeEndpoint(t, http.StatusServiceUnavailable)
	upstream := config.UpstreamConfig{Name: "fixture-channel", BaseURL: server.URL + "/"}
	got := PingSingleBaseURLUpstream(upstream, buildProbeRequest)
	assert.Equal(t, false, got["success"])
	assert.Equal(t, http.StatusServiceUnavailable, got["statusCode"])
	assert.Equal(t, "error", got["status"])
	assert.GreaterOrEqual(t, got["latency"], int64(0))

	buildFailure := func(config.UpstreamConfig, string) (*http.Request, error) {
		return nil, errors.New("fixture build failure")
	}
	got = PingSingleBaseURLUpstream(upstream, buildFailure)
	assert.Equal(t, "req_creation_failed", got["error"])
	assert.Equal(t, false, got["success"])

	got = PingSingleBaseURLUpstream(config.UpstreamConfig{}, buildFailure)
	assert.Equal(t, "No base URL configured", got["error"])
	assert.Equal(t, false, got["success"])
}

func TestChannelHealthProbeCompletesBatchWhenSomeEndpointsFail(t *testing.T) {
	unavailable := newProbeEndpoint(t, http.StatusServiceUnavailable)
	ready := newProbeEndpoint(t, http.StatusNoContent)
	expected := []config.UpstreamConfig{
		{Name: "ready channel", BaseURL: ready.URL},
		{Name: "temporarily unavailable", BaseURL: unavailable.URL},
		{Name: "missing endpoint"},
	}
	for _, tc := range []struct {
		wrap bool
		key  string
	}{{true, "channels"}, {false, "results"}} {
		got := PingAllSingleBaseURLUpstreams(expected, buildProbeRequest, tc.wrap)
		results, ok := got[tc.key].([]fiber.Map)
		require.True(t, ok)
		require.Len(t, results, 3)
		for i, result := range results {
			assert.Equal(t, i, result["index"])
			assert.Equal(t, i, result["id"])
			assert.Equal(t, expected[i].Name, result["name"])
			assert.Equal(t, i == 0, result["success"])
		}
	}
}

func TestMultiEndpointProbePrefersAHealthyResult(t *testing.T) {
	ready := newProbeEndpoint(t, http.StatusNoContent)
	unavailable := newProbeEndpoint(t, http.StatusServiceUnavailable)
	expected := []config.UpstreamConfig{
		{Name: "has usable endpoint", BaseURLs: []string{unavailable.URL, ready.URL}},
		{Name: "no endpoint"},
		{Name: "all endpoints fail", BaseURLs: []string{unavailable.URL, unavailable.URL + "/alternate"}},
		{Name: "single endpoint", BaseURLs: []string{ready.URL}},
	}
	got := PingAllMultiBaseURLUpstreams(expected, buildProbeRequest)
	require.Len(t, got, len(expected))
	byName := make(map[string]fiber.Map, len(got))
	for _, result := range got {
		byName[result["name"].(string)] = result
	}
	for index, channel := range expected {
		result, exists := byName[channel.Name]
		require.True(t, exists)
		assert.Equal(t, index, result["id"])
		assert.Equal(t, index == 0 || index == 3, result["success"])
	}
	assert.Equal(t, "healthy", byName["has usable endpoint"]["status"])
	assert.Equal(t, "no_base_url", byName["no endpoint"]["error"])
	assert.Equal(t, "error", byName["all endpoints fail"]["status"])
	assert.Equal(t, http.StatusNoContent, byName["single endpoint"]["statusCode"])
}

func TestEndpointProbeReturnsCanceledTransportError(t *testing.T) {
	server := newProbeEndpoint(t, http.StatusOK)
	buildCanceled := func(upstream config.UpstreamConfig, baseURL string) (*http.Request, error) {
		req, err := buildProbeRequest(upstream, baseURL)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithCancel(req.Context())
		cancel()
		return req.WithContext(ctx), nil
	}
	got := PingSingleBaseURLUpstream(config.UpstreamConfig{BaseURL: server.URL}, buildCanceled)
	assert.Equal(t, false, got["success"])
	assert.Contains(t, got["error"], "context canceled")
}

func newProbeEndpoint(t *testing.T, status int) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/health" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(server.Close)
	return server
}

func buildProbeRequest(_ config.UpstreamConfig, baseURL string) (*http.Request, error) {
	return http.NewRequest(http.MethodGet, baseURL+"/health", nil)
}
