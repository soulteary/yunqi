package images

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/session"
	"github.com/soulteary/yunqi/internal/warmup"
)

const fixtureImageGeneration = `{"model":"gpt-image-2","prompt":"fixture image","size":"1024x1024","quality":"high"}`
const fixtureImageResult = `{"created":123,"data":[{"b64_json":"Zml4dHVyZQ=="}],"usage":{"input_tokens":2,"output_tokens":3}}`

func TestImagesProxySingleChannelForwardsEditsWithDefaultModel(t *testing.T) {
	provider, calls := newImagesProxyProvider(t, "/v1/images/edits", "fixture-edit-key", "gpt-image-2", 200, fixtureImageResult)
	proxy, usage := newImagesProxyFixture(t, imagesProxyUpstream("edit", provider.URL, "fixture-edit-key"))
	response := imagesProxyRequest(proxy, "/v1/images/edits", `{"prompt":"add border","image":[{"image_url":"fixture-input"}]}`, "test-key")
	assertImagesProxyResponse(t, response, 200, fixtureImageResult)
	if calls.Load() != 1 {
		t.Fatalf("edit provider received %d requests; want 1", calls.Load())
	}
	assertImagesProxyMetrics(t, usage, 1, 0)
}

func TestImagesProxyFailsOverToHealthyChannelAndRecordsOneSuccess(t *testing.T) {
	primary, primaryCalls := newImagesProxyProvider(t, "/v1/images/generations", "fixture-primary", "gpt-image-2", 503,
		`{"error":{"message":"fixture unavailable","type":"overloaded"}}`)
	backup, backupCalls := newImagesProxyProvider(t, "/v1/images/generations", "fixture-backup", "gpt-image-2", 200, fixtureImageResult)
	proxy, usage := newImagesProxyFixture(t, imagesProxyUpstream("primary", primary.URL, "fixture-primary"), imagesProxyUpstream("backup", backup.URL, "fixture-backup"))
	response := imagesProxyRequest(proxy, "/v1/images/generations", fixtureImageGeneration, "test-key")
	assertImagesProxyResponse(t, response, 200, fixtureImageResult)
	if primaryCalls.Load() != 1 || backupCalls.Load() != 1 {
		t.Fatalf("provider calls primary=%d backup=%d; want 1 each", primaryCalls.Load(), backupCalls.Load())
	}
	assertImagesProxyMetrics(t, usage, 1, 1)
}

func TestImagesProxyPassesThroughTerminalProviderFailure(t *testing.T) {
	const providerError = `{"error":{"message":"fixture unavailable","type":"overloaded"}}`
	for _, multiple := range []bool{false, true} {
		name := "single channel"
		if multiple {
			name = "multiple channels"
		}
		t.Run(name, func(t *testing.T) {
			primary, primaryCalls := newImagesProxyProvider(t, "/v1/images/generations", "fixture-primary", "gpt-image-2", 503, providerError)
			upstreams := []config.UpstreamConfig{imagesProxyUpstream("primary", primary.URL, "fixture-primary")}
			var backupCalls *atomic.Int32
			if multiple {
				var backup *httptest.Server
				backup, backupCalls = newImagesProxyProvider(t, "/v1/images/generations", "fixture-backup", "gpt-image-2", 503, providerError)
				upstreams = append(upstreams, imagesProxyUpstream("backup", backup.URL, "fixture-backup"))
			}
			proxy, usage := newImagesProxyFixture(t, upstreams...)
			response := imagesProxyRequest(proxy, "/v1/images/generations", fixtureImageGeneration, "test-key")
			assertImagesProxyResponse(t, response, 503, providerError)
			if primaryCalls.Load() != 1 || (backupCalls != nil && backupCalls.Load() != 1) {
				t.Fatal("the proxy should try each configured channel once")
			}
			assertImagesProxyMetrics(t, usage, 0, int64(len(upstreams)))
		})
	}
}

func TestImagesProxyStreamsLargerPayloadAcrossReadBoundaries(t *testing.T) {
	partial := `data: {"type":"image_generation.partial_image","b64_json":"` + strings.Repeat("Zm9v", 4000) + "\"}\n\n"
	completed := "data: {\"type\":\"image_generation.completed\",\"b64_json\":\"YmFy\"}\n\n"
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Stream bool }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !request.Stream {
			t.Errorf("provider did not receive a streaming request: %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, partial)
		_, _ = io.WriteString(w, completed)
	}))
	t.Cleanup(provider.Close)
	proxy, usage := newImagesProxyFixture(t, imagesProxyUpstream("stream", provider.URL, "fixture-stream"))
	request := `{"model":"gpt-image-2","prompt":"fixture stream","stream":true}`
	response := imagesProxyRequest(proxy, "/v1/images/generations", request, "test-key")
	assertImagesProxyResponse(t, response, http.StatusOK, partial+completed)
	if !strings.HasPrefix(response.Header().Get("Content-Type"), "text/event-stream") || !response.Flushed {
		t.Errorf("response did not preserve streaming headers and flush, got %+v (flushed=%t)", response.Header(), response.Flushed)
	}
	assertImagesProxyMetrics(t, usage, 1, 0)
}

func TestImagesProxyRejectsRequestsBeforeProviderSelection(t *testing.T) {
	for _, test := range []struct {
		name, path, body, key string
		status                int
		message               string
	}{
		{"unsupported operation", "/v1/images/other", `{}`, "test-key", 404, "endpoint_not_found"},
		{"malformed generation", "/v1/images/generations", `{`, "test-key", 400, "invalid_json"},
		{"malformed edit", "/v1/images/edits", `{`, "test-key", 400, "invalid_json"},
		{"no upstream", "/v1/images/generations", fixtureImageGeneration, "test-key", 503, "No Images upstream configured"},
	} {
		t.Run(test.name, func(t *testing.T) {
			proxy, usage := newImagesProxyFixture(t)
			response := imagesProxyRequest(proxy, test.path, test.body, test.key)
			if response.Code != test.status || !strings.Contains(response.Body.String(), test.message) {
				t.Fatalf("response = %d %s; want %d containing %q", response.Code, response.Body, test.status, test.message)
			}
			assertImagesProxyMetrics(t, usage, 0, 0)
		})
	}
}

func newImagesProxyFixture(t *testing.T, upstreams ...config.UpstreamConfig) (http.Handler, *metrics.MetricsManager) {
	t.Helper()
	manager := newImagesTestConfigManager(t)
	t.Cleanup(func() { _ = manager.Close() })
	manager.CloseWatcher()
	for _, upstream := range upstreams {
		if err := manager.AddImagesUpstream(upstream); err != nil {
			t.Fatal(err)
		}
	}
	usage := metrics.NewMetricsManager()
	t.Cleanup(usage.Stop)
	sch := scheduler.NewChannelScheduler(manager, nil, nil, nil, nil, usage,
		session.NewTraceAffinityManager(), warmup.NewURLManager(10*time.Second, 3))
	t.Cleanup(sch.GetVectorsMetricsManager().Stop)
	t.Cleanup(sch.Stop)
	app := httpbridge.NewApp()
	app.Post("/v1/images/*", Handler(newImagesTestEnvConfig(), manager, sch))
	return httpbridge.Handler(app), usage
}

func imagesProxyUpstream(name, url, key string) config.UpstreamConfig {
	return config.UpstreamConfig{Name: name, BaseURL: url, ServiceType: "openai", APIKeys: []string{key}, Status: "active"}
}

func newImagesProxyProvider(t *testing.T, path, key, model string, status int, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	calls := new(atomic.Int32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		var request map[string]any
		if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
			t.Errorf("provider image request was not JSON: %v", err)
		}
		if req.URL.Path != path || req.Header.Get("Authorization") != "Bearer "+key || request["model"] != model {
			t.Errorf("provider received path %q, auth %q, model %v", req.URL.Path, req.Header.Get("Authorization"), request["model"])
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return server, calls
}

func imagesProxyRequest(proxy http.Handler, path, body, key string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+key)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	proxy.ServeHTTP(response, request)
	return response
}

func assertImagesProxyResponse(t *testing.T, response *httptest.ResponseRecorder, wantStatus int, wantBody string) {
	t.Helper()
	if response.Code != wantStatus || response.Body.String() != wantBody {
		t.Fatalf("response = %d %s; want %d %s", response.Code, response.Body, wantStatus, wantBody)
	}
}

func assertImagesProxyMetrics(t *testing.T, usage *metrics.MetricsManager, wantSuccess, wantFailure int64) {
	t.Helper()
	var success, failure int64
	for _, row := range usage.GetAllKeyMetrics() {
		success += row.SuccessCount
		failure += row.FailureCount
		if row.ActiveRequests != 0 {
			t.Errorf("provider still has %d active requests after the response completed", row.ActiveRequests)
		}
	}
	if success != wantSuccess || failure != wantFailure {
		t.Errorf("metrics successes=%d failures=%d; want %d and %d", success, failure, wantSuccess, wantFailure)
	}
}
