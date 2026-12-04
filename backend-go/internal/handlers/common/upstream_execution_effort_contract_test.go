package common

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestUpstreamExecutionPinOnlyFillsSupportedUndecidedEffort(t *testing.T) {
	for _, tc := range []struct {
		name, pin, want string
		withLegacyModel bool
	}{
		{name: "supported pin fills cached endpoint target", pin: "medium", want: "medium"},
		{name: "unsupported pin keeps provider request", pin: "off", want: "low", withLegacyModel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			received := make(chan []byte, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				select {
				case received <- body:
				default:
					t.Error("upstream received more than one request")
				}
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			t.Cleanup(server.Close)
			cfg, sch, mm, cleanup := newTestFailoverDependencies(t, config.UpstreamConfig{
				Name: "fixture", ChannelUID: "fixture-route", Status: "active", ServiceType: "openai", BaseURL: server.URL, APIKeys: []string{"fixture-key"},
				ModelCapabilities: map[string]config.UpstreamModelCapability{
					"fixture-provider-model": {ReasoningEfforts: []string{"low", "medium", "high"}},
				},
			})
			t.Cleanup(cleanup)
			channel := cfg.GetConfig().Upstream[0]
			target := &autopilot.ResolvedRouteTarget{Model: "fixture-provider-model"}
			policy := &autopilot.EndpointAttemptPolicy{
				ResolvedTargetForBinding: func(_, _, _ string) (*autopilot.ResolvedRouteTarget, string) {
					return nil, "fixture-binding-miss"
				},
				ResolvedTargetByEndpointUID: func(_ string) (*autopilot.ResolvedRouteTarget, string) { return target, "" },
			}
			if tc.withLegacyModel {
				policy.ResolvedTargetByEndpointUID = func(_ string) (*autopilot.ResolvedRouteTarget, string) { return nil, "fixture-cached-miss" }
				policy.ResolvedModelByEndpointUID = func(_ string) string { return target.Model }
			}
			body := []byte(`{"model":"fixture-client-model","reasoning_effort":"low","messages":[{"role":"user","content":"hello"}]}`)
			writer := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(writer)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body)))
			handled, key, _, failover, _, err := TryUpstreamWithAllKeys(
				c, &config.EnvConfig{}, cfg, sch, scheduler.ChannelKindMessages, "Messages", mm, &channel, BuildDefaultURLResults([]string{server.URL}),
				body, nil, false,
				func(upstream *config.UpstreamConfig, failed map[string]bool) (string, error) {
					return cfg.GetNextAPIKey(upstream, failed, "Messages")
				},
				func(c fiber.Ctx, upstream *config.UpstreamConfig, _ string) (*http.Request, error) {
					return http.NewRequestWithContext(httpbridge.Request(c).Context(), http.MethodPost, upstream.BaseURL, bytes.NewReader(GetEffectiveRequestBody(c, nil)))
				},
				nil, nil, nil,
				func(c fiber.Ctx, resp *http.Response, _ *config.UpstreamConfig, _ string, _ []byte) (*types.Usage, error) {
					defer func() { _ = resp.Body.Close() }()
					return nil, PassthroughResponse(c, resp)
				},
				"fixture-client-model", "", 0, sch.GetChannelLogStore(scheduler.ChannelKindMessages),
				WithEndpointAttemptPolicy(policy), WithExecutionPin("", tc.pin),
			)
			require.NoError(t, err)
			assert.True(t, handled)
			assert.Equal(t, "fixture-key", key)
			assert.Nil(t, failover)
			require.Len(t, received, 1)
			payload := <-received
			assert.Equal(t, target.Model, gjson.GetBytes(payload, "model").String())
			assert.Equal(t, tc.want, gjson.GetBytes(payload, "reasoning_effort").String())
			assert.Empty(t, target.Effort)
			assert.False(t, target.EffortDecided)
		})
	}
}
