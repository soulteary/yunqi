package gemini

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/session"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/soulteary/yunqi/internal/warmup"
)

const geminiProxyGeneration = `{"contents":[{"role":"user","parts":[{"text":"fixture prompt"}]}]}`
const geminiProxyResult = `{"candidates":[{"content":{"role":"model","parts":[{"text":"backup result"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":19,"cachedContentTokenCount":5,"candidatesTokenCount":4}}`
const geminiProxyUnavailable = `{"error":{"code":503,"message":"fixture temporarily unavailable","status":"UNAVAILABLE"}}`

func TestGeminiProxyRetriesEmptyUpstreamAndRetainsSuccessfulUsage(t *testing.T) {
	primary, primaryCalls := newGeminiProxyChannel(t, "primary", 200, `{"candidates":[]}`)
	backup, backupCalls := newGeminiProxyChannel(t, "backup", 200, geminiProxyResult)
	router, records := newGeminiProxyOutcomeRouter(t, primary, backup)
	response := performGeminiHandlerRequest(t, router, "gemini-2.0-flash", geminiProxyGeneration)
	var output types.GeminiResponse
	if err := json.Unmarshal(response.Body.Bytes(), &output); err != nil || response.Code != http.StatusOK {
		t.Fatalf("Gemini response = %d %s, decode error %v", response.Code, response.Body, err)
	}
	if len(output.Candidates) != 1 || output.UsageMetadata == nil || output.UsageMetadata.CachedContentTokenCount != 5 ||
		output.UsageMetadata.PromptTokenCount != 19 || !strings.Contains(response.Body.String(), "backup result") {
		t.Errorf("Gemini response lost the delivered candidate or usage: %s", response.Body)
	}
	if primaryCalls.Load() != 1 || backupCalls.Load() != 1 {
		t.Errorf("Gemini provider attempts = primary %d, backup %d; want one each", primaryCalls.Load(), backupCalls.Load())
	}
	stats := records.ToResponse(0, backup.BaseURL, backup.APIKeys, "gemini", 0).TimeWindows["1h"]
	if stats.SuccessCount != 1 || stats.InputTokens != 14 || stats.OutputTokens != 4 {
		t.Errorf("successful Gemini attempt metrics = %+v; want 14 uncached input and 4 output tokens", stats)
	}
}

func TestGeminiProxyPassesThroughTerminalUpstreamErrors(t *testing.T) {
	for _, channels := range []int{1, 2} {
		name := "single channel"
		if channels == 2 {
			name = "multiple channels"
		}
		t.Run(name, func(t *testing.T) {
			primary, primaryCalls := newGeminiProxyChannel(t, "primary", 503, geminiProxyUnavailable)
			upstreams := []config.UpstreamConfig{primary}
			var backupCalls *atomic.Int32
			if channels == 2 {
				var backup config.UpstreamConfig
				backup, backupCalls = newGeminiProxyChannel(t, "backup", 503, geminiProxyUnavailable)
				upstreams = append(upstreams, backup)
			}
			router, _ := newGeminiProxyOutcomeRouter(t, upstreams...)
			response := performGeminiHandlerRequest(t, router, "gemini-2.0-flash", geminiProxyGeneration)
			if response.Code != http.StatusServiceUnavailable || response.Body.String() != geminiProxyUnavailable {
				t.Fatalf("terminal Gemini provider response = %d %s", response.Code, response.Body)
			}
			if primaryCalls.Load() != 1 || (backupCalls != nil && backupCalls.Load() != 1) {
				t.Error("each configured Gemini channel should be attempted once")
			}
		})
	}
}

func TestGeminiProxyValidatesRequestAndChannelBeforeUsingProvider(t *testing.T) {
	noCredential := config.UpstreamConfig{Name: "no access key", BaseURL: "http://127.0.0.1:1", Status: "active", ServiceType: "gemini"}
	for _, test := range []struct {
		name, model, body, expected string
		status                      int
		upstreams                   []config.UpstreamConfig
	}{
		{"malformed JSON", "gemini-2.0-flash", `{`, "INVALID_ARGUMENT", 400, nil},
		{"no configuration", "gemini-2.0-flash", geminiProxyGeneration, "No Gemini upstream configured", 503, nil},
		{"no access key", "gemini-2.0-flash", geminiProxyGeneration, "No API keys configured", 503, []config.UpstreamConfig{noCredential}},
	} {
		t.Run(test.name, func(t *testing.T) {
			router, records := newGeminiProxyOutcomeRouter(t, test.upstreams...)
			response := performGeminiHandlerRequest(t, router, test.model, test.body)
			if response.Code != test.status || !strings.Contains(response.Body.String(), test.expected) {
				t.Fatalf("Gemini response = %d %s; want %d containing %q", response.Code, response.Body, test.status, test.expected)
			}
			if len(records.GetAllKeyMetrics()) != 0 {
				t.Error("request rejected before provider selection recorded a provider attempt")
			}
		})
	}
}

func newGeminiProxyOutcomeRouter(t *testing.T, upstreams ...config.UpstreamConfig) (*fiber.App, *metrics.MetricsManager) {
	t.Helper()
	manager := setupGeminiTestConfigManager(t, upstreams)
	manager.CloseWatcher()
	records := metrics.NewMetricsManager()
	t.Cleanup(records.Stop)
	router := scheduler.NewChannelScheduler(manager, nil, nil, records, nil, nil,
		session.NewTraceAffinityManager(), warmup.NewURLManager(time.Second, 3))
	t.Cleanup(router.GetVectorsMetricsManager().Stop)
	t.Cleanup(router.Stop)
	env := &config.EnvConfig{ProxyAccessKey: "secret-key", MaxRequestBodySize: 1024 * 1024}
	app := httpbridge.NewApp()
	app.Post("/v1beta/models/*", Handler(env, manager, router))
	return app, records
}

func newGeminiProxyChannel(t *testing.T, name string, status int, body string) (config.UpstreamConfig, *atomic.Int32) {
	t.Helper()
	calls := new(atomic.Int32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		if req.URL.Path != "/v1beta/models/gemini-2.0-flash:generateContent" || req.Method != http.MethodPost {
			t.Errorf("unexpected Gemini provider request %s %s", req.Method, req.URL.Path)
		}
		var incoming types.GeminiRequest
		if err := json.NewDecoder(req.Body).Decode(&incoming); err != nil || len(incoming.Contents) != 1 || incoming.Contents[0].Role != "user" {
			t.Errorf("Gemini provider request content = %+v (%v)", incoming.Contents, err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return config.UpstreamConfig{Name: name, BaseURL: server.URL, APIKeys: []string{"fixture-" + name}, Status: "active", ServiceType: "gemini"}, calls
}
