package messages

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMessagesRejectsUnavailableSingleChannelBeforeContactingProvider(t *testing.T) {
	for _, tc := range []struct {
		name, service, wantBody string
		noChannel, noKey        bool
		contextWindow           int
		status                  int
	}{
		{name: "no channel", noChannel: true, status: 503, wantBody: "NO_UPSTREAM"},
		{name: "channel without a key", noKey: true, status: 503, wantBody: "NO_API_KEYS"},
		{name: "unknown service", service: "fixture-unknown", status: 400, wantBody: "Unsupported service type"},
		{name: "insufficient model context", contextWindow: 8, status: 400, wantBody: "CONTEXT_WINDOW_EXCEEDED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				t.Error("unusable channel must not contact the provider")
				w.WriteHeader(http.StatusInternalServerError)
			}))
			t.Cleanup(provider.Close)
			contextRoutingEnabled := true
			cfg := config.Config{ContextRouting: config.ContextRoutingConfig{Enabled: &contextRoutingEnabled}}
			if !tc.noChannel {
				service := tc.service
				if service == "" {
					service = "claude"
				}
				upstream := config.UpstreamConfig{
					Name: "fixture-channel", BaseURL: provider.URL, ServiceType: service, Status: "active", AllowUnknownContext: true,
				}
				if !tc.noKey {
					upstream.APIKeys = []string{"fixture-key"}
				}
				if tc.contextWindow > 0 {
					upstream.ModelCapabilities = map[string]config.UpstreamModelCapability{
						"fixture-model": {ContextWindowTokens: tc.contextWindow},
					}
				}
				cfg.Upstream = []config.UpstreamConfig{upstream}
			}
			manager := setupModelsConfigManager(t, cfg)
			env := &config.EnvConfig{ProxyAccessKey: "secret-key", MaxRequestBodySize: 1024 * 1024}
			router := httpbridge.NewApp()
			router.Post("/v1/messages", Handler(env, manager, newModelsTestScheduler(manager)))
			body := `{"model":"fixture-model","max_tokens":10,"messages":[{"role":"user","content":"` + strings.Repeat("fixture word ", 100) + `"}]}`
			got := performMessagesHandlerRequest(t, router, body)
			require.Equal(t, tc.status, got.Code, got.Body.String())
			assert.Contains(t, got.Body.String(), tc.wantBody)
		})
	}
}

func TestMessagesMultiChannelFallbackDeliversOnlySelectedResponse(t *testing.T) {
	const answer = `{"id":"msg_fixture","type":"message","role":"assistant","model":"fixture-model","content":[{"type":"text","text":"fallback answer"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":2}}`
	for _, tc := range []struct {
		name, backupBody string
		backupCode, want int
	}{
		{name: "backup succeeds", backupCode: http.StatusOK, backupBody: answer, want: http.StatusOK},
		{name: "both providers fail", backupCode: http.StatusBadGateway, backupBody: `{"error":{"message":"backup unavailable"}}`, want: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var primaryCalls, backupCalls atomic.Int32
			primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				primaryCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, `{"error":{"message":"primary unavailable"}}`)
			}))
			t.Cleanup(primary.Close)
			backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				backupCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.backupCode)
				_, _ = io.WriteString(w, tc.backupBody)
			}))
			t.Cleanup(backup.Close)
			manager := setupMessagesTestConfigManager(t, []config.UpstreamConfig{
				{Name: "primary", ChannelUID: "fixture-primary", BaseURL: primary.URL, ServiceType: "claude", Status: "active",
					APIKeys: []string{"fixture-primary-key"}, AllowUnknownContext: true, Priority: 1},
				{Name: "backup", ChannelUID: "fixture-backup", BaseURL: backup.URL, ServiceType: "claude", Status: "active",
					APIKeys: []string{"fixture-backup-key"}, AllowUnknownContext: true, Priority: 2},
			})
			channelScheduler := newModelsTestScheduler(manager)
			require.True(t, channelScheduler.IsMultiChannelMode(scheduler.ChannelKindMessages))
			env := &config.EnvConfig{ProxyAccessKey: "secret-key", MaxRequestBodySize: 1024 * 1024}
			router := httpbridge.NewApp()
			router.Post("/v1/messages", Handler(env, manager, channelScheduler))
			got := performMessagesHandlerRequest(t, router, `{"model":"fixture-model","max_tokens":10,"messages":[{"role":"user","content":"fixture request"}]}`)
			require.Equal(t, tc.want, got.Code, got.Body.String())
			assert.EqualValues(t, 1, primaryCalls.Load())
			assert.EqualValues(t, 1, backupCalls.Load())
			assert.NotContains(t, got.Body.String(), "primary unavailable")
			if tc.want == http.StatusOK {
				assert.Contains(t, got.Body.String(), "fallback answer")
			} else {
				assert.JSONEq(t, `{"type":"error","error":{"type":"service_unavailable","message":"All upstream channels are currently unavailable"}}`, got.Body.String())
			}
		})
	}
}
