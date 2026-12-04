package autopilot

import (
	"context"
	"encoding/json"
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

func TestProviderQualitySampleClassifiesTransportAndResponseFailures(t *testing.T) {
	for _, test := range []struct {
		name       string
		service    string
		status     int
		body       string
		truncated  bool
		cancel     bool
		want       string
		wantStatus int
	}{
		{"unsupported protocol", "vectors", http.StatusOK, "{}", false, false, "request_build_failed", 0},
		{"cancelled before request", "openai", http.StatusOK, "{}", false, true, "request_timeout", 0},
		{"provider HTTP response", "openai", http.StatusTooManyRequests, `{"error":"busy"}`, false, false, "upstream_http_429", http.StatusTooManyRequests},
		{"interrupted response body", "openai", http.StatusOK, "{}", true, false, "response_read_failed", http.StatusOK},
		{"oversized response", "openai", http.StatusOK, strings.Repeat("a", 130), false, false, "response_too_large", http.StatusOK},
		{"provider returned no text", "openai", http.StatusOK, `{"choices":[]}`, false, false, "invalid_response", http.StatusOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if test.truncated {
					w.Header().Set("Content-Length", "64")
				}
				w.WriteHeader(test.status)
				if _, err := io.WriteString(w, test.body); err != nil {
					t.Errorf("write fixture response: %v", err)
				}
			}))
			t.Cleanup(server.Close)
			probe := &ProviderQualityProbe{config: ProviderQualityProbeConfig{RequestTimeout: 3 * time.Second, MaxResponseBody: 128}}
			profile := &KeyEndpointProfile{BaseURL: server.URL, ServiceType: test.service}
			upstream := &config.UpstreamConfig{BaseURL: server.URL, ServiceType: test.service}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if test.cancel {
				cancel()
			}
			result := probe.runSample(ctx, profile, upstream, "fixture-probe-key", "fixture-model", 2)
			require.Equal(t, 2, result.Index)
			require.Equal(t, test.want, result.ErrorCode)
			require.Equal(t, test.wantStatus, result.StatusCode)
			require.Zero(t, result.Score)
		})
	}
}

func TestProviderQualityTextExtractionUsesRecognizedProtocolShapes(t *testing.T) {
	for _, test := range []struct {
		protocol string
		body     string
		want     string
	}{
		{"messages", `{"content":[{"text":"first","parts":[{"text":"second"}]},"third"]}`, "first\nsecond\nthird"},
		{"openai-chat", `{"choices":[false,{"message":{"content":["first",{"content":"second"}]}},{"text":"third"}]}`, "first\nsecond\nthird"},
		{"responses", `{"output_text":"first","output":[null,{"content":[{"text":"second"}],"text":"third"}]}`, "first\nsecond\nthird"},
		{"gemini", `{"candidates":[null,{"content":{"parts":[{"text":"first"},{"text":"second"}]}}]}`, "first\nsecond"},
		{"openai", `{"output_text":"fallback"}`, "fallback"},
		{"gemini", `{"content":[{"text":"fallback"}],"choices":42}`, "fallback"},
	} {
		t.Run(fmt.Sprintf("%s/%s", test.protocol, test.want), func(t *testing.T) {
			got, ok := extractProviderQualityText(test.protocol, []byte(test.body))
			require.True(t, ok)
			require.Equal(t, test.want, got)
		})
	}
	_, ok := extractProviderQualityText("gemini", []byte(`{"candidates":[`))
	require.False(t, ok)
	_, ok = extractProviderQualityText("messages", []byte(`{"content":["  ",{},null]}`))
	require.False(t, ok)
}

func TestProviderQualityRouteReportsBudgetAndSkipsRetryAfterExhaustion(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":"fixture unavailable"}`)
	}))
	t.Cleanup(server.Close)
	probe, _, endpoint := newProviderQualityProbeFixture(t, server.URL, "fixture-probe-key", 1)
	router := httpbridge.NewApp()
	router.Get("/budget", handleProviderQualityBudget(probe))
	router.Post("/probe", handleProviderQualityProbe(probe))

	invalid := performRawRequest(router, http.MethodPost, "/probe", []byte(`{`))
	require.Equal(t, http.StatusBadRequest, invalid.Code)
	require.Contains(t, invalid.Body.String(), "invalid_json")
	missing := performJSONRequest(t, router, http.MethodPost, "/probe", ProviderQualityProbeRequest{
		EndpointUID: "missing", ModelID: "fixture-model",
	})
	require.Equal(t, http.StatusNotFound, missing.Code)
	require.Zero(t, calls.Load())

	request := ProviderQualityProbeRequest{EndpointUID: endpoint.EndpointUID, ModelID: "fixture-model"}
	first := performJSONRequest(t, router, http.MethodPost, "/probe", request)
	require.Equal(t, http.StatusOK, first.Code)
	var result ProviderQualityProbeResult
	require.NoError(t, json.Unmarshal(first.Body.Bytes(), &result))
	require.Equal(t, "no_valid_sample", result.PersistNote)
	require.False(t, result.Persisted)
	require.Len(t, result.Samples, 1)
	require.Equal(t, "upstream_http_503", result.Samples[0].ErrorCode)
	require.NotContains(t, first.Body.String(), "fixture unavailable")

	exhausted := performJSONRequest(t, router, http.MethodPost, "/probe", request)
	require.Equal(t, http.StatusTooManyRequests, exhausted.Code)
	require.Contains(t, exhausted.Body.String(), "probe_budget_exhausted")
	require.EqualValues(t, 1, calls.Load())
	budget := performRawRequest(router, http.MethodGet, "/budget", nil)
	require.Equal(t, http.StatusOK, budget.Code)
	var state ProviderQualityBudgetState
	require.NoError(t, json.Unmarshal(budget.Body.Bytes(), &state))
	require.EqualValues(t, 1, state.Used)
	require.Zero(t, state.Remaining)
}
