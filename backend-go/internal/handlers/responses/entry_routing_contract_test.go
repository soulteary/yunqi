package responses

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponsesEndpointsRejectInvalidRequestsBeforeProviderSelection(t *testing.T) {
	const completion = "/v1/responses"
	const compact = "/v1/responses/compact"
	const input = `{"model":"fixture-model","store":false,"input":"fixture request"}`
	for _, tc := range []struct {
		name, path, body, key string
		noChannel, noKey      bool
		contextWindow         int
		status                int
		errorMarker           string
	}{
		{name: "completion requires authentication", path: completion, body: input, status: 401},
		{name: "compact requires authentication", path: compact, body: input, status: 401},
		{name: "completion body limit", path: completion, key: "secret-key", body: strings.Repeat("x", 2049), status: 413},
		{name: "compact body limit", path: compact, key: "secret-key", body: strings.Repeat("x", 2049), status: 413},
		{name: "missing completion provider", path: completion, key: "secret-key", body: input, noChannel: true, status: 503, errorMarker: "NO_RESPONSES_UPSTREAM"},
		{name: "missing compact provider", path: compact, key: "secret-key", body: input, noChannel: true, status: 503, errorMarker: "Responses"},
		{name: "missing completion credential", path: completion, key: "secret-key", body: input, noKey: true, status: 503, errorMarker: "NO_API_KEYS"},
		{name: "missing compact credential", path: compact, key: "secret-key", body: input, noKey: true, status: 503, errorMarker: "API"},
		{name: "completion exceeds model context", path: completion, key: "secret-key", body: input, contextWindow: 1, status: 400, errorMarker: "CONTEXT_WINDOW_EXCEEDED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var upstreams []config.UpstreamConfig
			if !tc.noChannel {
				provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					t.Error("invalid request reached the provider")
					w.WriteHeader(http.StatusBadRequest)
				}))
				t.Cleanup(provider.Close)
				upstream := config.UpstreamConfig{Name: "fixture", BaseURL: provider.URL, ServiceType: "responses", Status: "active"}
				if !tc.noKey {
					upstream.APIKeys = []string{"fixture-key"}
				}
				if tc.contextWindow > 0 {
					upstream.ModelCapabilities = map[string]config.UpstreamModelCapability{
						"fixture-model": {ContextWindowTokens: tc.contextWindow},
					}
				}
				upstreams = []config.UpstreamConfig{upstream}
			}
			router, _ := newResponsesEntryFixture(t, upstreams)
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			if tc.key != "" {
				req.Header.Set("x-api-key", tc.key)
			}
			got := httptest.NewRecorder()
			httpbridge.Handler(router).ServeHTTP(got, req)
			require.Equal(t, tc.status, got.Code, got.Body.String())
			if tc.errorMarker != "" {
				assert.Contains(t, got.Body.String(), tc.errorMarker)
			}
		})
	}
}

func TestResponsesMainRouteFallsBackAndSanitizesExhaustion(t *testing.T) {
	const completion = `{"id":"resp_backup","model":"fixture-model","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"fallback answer"}]}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`
	for _, tc := range []struct {
		name, body string
		status     int
		want       int
	}{
		{name: "fallback succeeds", status: http.StatusOK, body: completion, want: http.StatusOK},
		{name: "fallback exhausted", status: http.StatusBadGateway, body: `{"error":{"message":"fixture backup failure"}}`, want: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var primaryCalls, backupCalls atomic.Int32
			primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				primaryCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, `{"error":{"message":"fixture primary failure"}}`)
			}))
			t.Cleanup(primary.Close)
			backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				backupCalls.Add(1)
				assert.Equal(t, "/v1/responses", r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(backup.Close)
			router, sch := newResponsesEntryFixture(t, []config.UpstreamConfig{
				{Name: "fixture-primary", ChannelUID: "fixture-primary", BaseURL: primary.URL, Status: "active",
					ServiceType: "responses", APIKeys: []string{"fixture-primary-key"}, AllowUnknownContext: true, Priority: 1},
				{Name: "fixture-backup", ChannelUID: "fixture-backup", BaseURL: backup.URL, Status: "active",
					ServiceType: "responses", APIKeys: []string{"fixture-backup-key"}, AllowUnknownContext: true, Priority: 2},
			})
			require.True(t, sch.IsMultiChannelMode(scheduler.ChannelKindResponses))
			got := performResponsesHandlerRequest(t, router, `{"model":"fixture-model","store":false,"input":"fixture request"}`)
			require.Equal(t, tc.want, got.Code, got.Body.String())
			assert.EqualValues(t, 1, primaryCalls.Load())
			assert.EqualValues(t, 1, backupCalls.Load())
			if tc.want == http.StatusOK {
				assert.Contains(t, got.Body.String(), "resp_backup")
				assert.Contains(t, got.Body.String(), "fallback answer")
			} else {
				assert.JSONEq(t, `{"type":"error","error":{"type":"service_unavailable","message":"All upstream channels are currently unavailable"}}`, got.Body.String())
			}
		})
	}
}

func newResponsesEntryFixture(t *testing.T, upstreams []config.UpstreamConfig) (*fiber.App, *scheduler.ChannelScheduler) {
	t.Helper()
	cfg := setupResponsesTestConfigManager(t, upstreams)
	mm := metrics.NewMetricsManager()
	t.Cleanup(mm.Stop)
	affinity := session.NewTraceAffinityManager()
	t.Cleanup(affinity.Stop)
	sch := scheduler.NewChannelScheduler(cfg, nil, mm, nil, nil, nil, affinity, nil)
	t.Cleanup(sch.GetVectorsMetricsManager().Stop)
	t.Cleanup(sch.Stop)
	env := &config.EnvConfig{ProxyAccessKey: "secret-key", MaxRequestBodySize: 2048}
	router := httpbridge.NewApp()
	router.Post("/v1/responses", Handler(env, cfg, nil, sch))
	router.Post("/v1/responses/compact", CompactHandler(env, cfg, nil, sch))
	return router, sch
}
