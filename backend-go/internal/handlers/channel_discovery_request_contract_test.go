package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestDiscoveryEndpointsValidateClientRequestsBeforeProbing(t *testing.T) {
	app := httpbridge.NewApp()
	app.Post("/discovery", ChannelDiscovery(nil))
	app.Post("/discovery-fast", ChannelDiscoveryFast(nil))
	handler := httpbridge.Handler(app)
	for _, endpoint := range []string{"/discovery", "/discovery-fast"} {
		for _, tc := range []struct{ name, payload, message string }{
			{"invalid JSON", "{", "invalid request body"},
			{"absent URL", `{"apiKey":"fixture"}`, "baseUrl is required"},
			{"unsupported URL scheme", `{"baseUrl":"mailto:fixture@example.test","apiKey":"fixture"}`, "仅允许 http/https"},
			{"absent credential", `{"baseUrl":"http://127.0.0.1:1","apiKey":"  "}`, "apiKey is required"},
		} {
			t.Run(endpoint+"/"+tc.name, func(t *testing.T) {
				response := postDiscoveryContractRequest(handler, endpoint, tc.payload)
				require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
				require.Contains(t, response.Body.String(), tc.message)
			})
		}
	}
}

func TestDiscoveryModelFetcherDistinguishesHTTPAndDecodingFailures(t *testing.T) {
	channel := &config.UpstreamConfig{ServiceType: "openai", BaseURL: "http://127.0.0.1:1", CustomHeaders: map[string]string{"X-Fixture": "configured"}}
	for _, tc := range []struct {
		name, body, warning string
		status              int
		cause               error
		wantModels          []string
	}{
		{"fetcher failure", "", "fixture fetch failed", 0, errors.New("fixture fetch failed"), nil},
		{"upstream rejection", `{"data":["ignored"]}`, "chat models handler returned HTTP 503", http.StatusServiceUnavailable, nil, nil},
		{"malformed response", "{", "no parseable models", http.StatusOK, nil, nil},
		{"mixed snapshot", `{"data":["model-a",{"id":"model-b"}," ","models/model-a"],"models":[{"name":"models/model-c"}]}`, "", http.StatusOK, nil, []string{"model-a", "model-b", "model-c"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fetcher := func(_ context.Context, req DiscoveryModelsFetchRequest) (DiscoveryModelsFetchResponse, error) {
				require.Equal(t, "chat", req.ChannelKind)
				require.Equal(t, "fixture-key", req.APIKey)
				require.Equal(t, channel.BaseURL, req.BaseURL)
				require.Equal(t, "configured", req.CustomHeaders["X-Fixture"])
				req.CustomHeaders["X-Fixture"] = "overwrite"
				return DiscoveryModelsFetchResponse{StatusCode: tc.status, URL: channel.BaseURL + "/v1/models", Body: []byte(tc.body)}, tc.cause
			}
			result := discoverTransientModelsForCandidate(t.Context(), channel, "chat", "fixture-key", ChannelDiscoveryModelFetchers{"chat": fetcher})
			require.Equal(t, "chat_models_handler", result.Source)
			require.Equal(t, tc.status, result.StatusCode)
			require.Equal(t, "configured", channel.CustomHeaders["X-Fixture"])
			if tc.warning != "" {
				require.Empty(t, result.Items)
				require.Len(t, result.Warnings, 1)
				require.Contains(t, result.Warnings[0], tc.warning)
			} else {
				require.Empty(t, result.Warnings)
				require.Equal(t, tc.wantModels, result.Items)
			}
		})
	}
}

func TestDiscoveryReportsCatalogFallbackAndFailedProbesIndependently(t *testing.T) {
	failed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	t.Cleanup(failed.Close)
	calls := atomic.Int32{}
	fetcher := func(_ context.Context, req DiscoveryModelsFetchRequest) (DiscoveryModelsFetchResponse, error) {
		calls.Add(1)
		return DiscoveryModelsFetchResponse{URL: req.BaseURL + "/models", StatusCode: http.StatusNotFound}, nil
	}
	app := httpbridge.NewApp()
	app.Post("/discovery", channelDiscoveryForTest(nil, ChannelDiscoveryModelFetchers{"chat": fetcher}))
	body, err := json.Marshal(ChannelDiscoveryRequest{BaseURL: failed.URL, APIKey: "fixture-key", ChannelKind: "chat", ServiceType: "openai"})
	require.NoError(t, err)
	response := postDiscoveryContractRequest(httpbridge.Handler(app), "/discovery", string(body))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var result ChannelDiscoveryResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
	require.Positive(t, calls.Load())
	require.Equal(t, "fallback", result.Models.Source)
	require.NotEmpty(t, result.Models.Items)
	require.Contains(t, result.Models.Warnings, "chat models handler returned HTTP 404")
	require.Contains(t, result.Models.Warnings, "models endpoint unavailable; used built-in probe candidates")
	require.NotEmpty(t, result.Protocols)
	for _, protocol := range result.Protocols {
		require.False(t, protocol.Success)
	}
	require.NotContains(t, response.Body.String(), "fixture-key")
}

func TestFastDiscoveryStopsAfterOpeningAnAvailableCatalog(t *testing.T) {
	available := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[{"id":"fixture-chat"}]}`)
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(available.Close)
	unusedCalls := atomic.Int32{}
	unused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		unusedCalls.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(unused.Close)
	keys := make([]string, fastDiscoveryMaxCombos+1)
	for i := range keys {
		keys[i] = fmt.Sprintf("fixture-key-%d", i)
	}
	app := httpbridge.NewApp()
	app.Post("/discovery-fast", ChannelDiscoveryFast(nil))
	body, err := json.Marshal(ChannelDiscoveryFastRequest{BaseURLs: []string{available.URL, unused.URL}, APIKeys: keys})
	require.NoError(t, err)
	response := postDiscoveryContractRequest(httpbridge.Handler(app), "/discovery-fast", string(body))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var result ChannelDiscoveryFastResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
	require.Equal(t, "chat", result.PrimaryKind)
	require.Equal(t, "fixture-chat", result.TestedModel)
	require.NotEmpty(t, result.TestedKeyHash)
	require.Zero(t, unusedCalls.Load())
}

func TestFastProtocolProbeStopsAfterBoundedRateLimitRetries(t *testing.T) {
	calls := atomic.Int32{}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, `{"error":{"message":"fixture rate limited"}}`, http.StatusTooManyRequests)
	}))
	t.Cleanup(provider.Close)
	pacer := newNoWaitDiscoveryPacer()
	channel := &config.UpstreamConfig{BaseURL: provider.URL, ServiceType: "openai", APIKeys: []string{"fixture-key"}}
	success, streaming, balanceFailure := fastProbeProtocol(t.Context(), channel, "chat", "fixture-model", time.Second, nil, pacer)
	require.False(t, success)
	require.False(t, streaming)
	require.False(t, balanceFailure)
	require.EqualValues(t, maxDiscovery429Retries+1, calls.Load())
	require.True(t, pacer.result().RateLimited)
	require.Less(t, pacer.result().EffectiveRPM, pacer.result().InitialRPM)
}

func postDiscoveryContractRequest(handler http.Handler, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	return response
}
