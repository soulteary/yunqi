package common

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/keypool"
	"github.com/soulteary/yunqi/internal/ratelimit"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/telemetry"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpstreamLocalQuotaRejectionReleasesChannelPermit(t *testing.T) {
	for _, tc := range []struct {
		name            string
		badChannelLimit bool
	}{
		{name: "cooled quota group falls back to independent key"},
		{name: "cooled channel builds no requests", badChannelLimit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const routeKey = "fixture-independent"
			const blockedKey = "fixture-cooled"
			const peerKey = "fixture-cooled-peer"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, r.Header.Get("X-Fixture-Key"))
			}))
			t.Cleanup(server.Close)
			channel := config.UpstreamConfig{
				Name: "fixture", ChannelUID: "fixture-limiter", Status: "active", ServiceType: "claude", BaseURL: server.URL,
				APIKeys: []string{routeKey, blockedKey, peerKey}, RateLimitMaxConcurrent: 1,
				APIKeyConfigs: []config.APIKeyConfig{
					{Key: routeKey}, {Key: blockedKey, QuotaGroup: "cooled-fixture"}, {Key: peerKey, QuotaGroup: "cooled-fixture"},
				},
			}
			cfg, sch, mm, cleanup := newTestFailoverDependencies(t, channel)
			t.Cleanup(cleanup)
			limiters := ratelimit.NewManager()
			t.Cleanup(limiters.Stop)
			sch.SetRateLimitManager(limiters)
			channelLimiter := limiters.GetOrCreate("Messages", 0, ratelimit.Config{MaxConcurrent: 1})
			var selectedKeys []string
			policy := &autopilot.EndpointAttemptPolicy{
				ResolvedTargetForBinding: func(_, _, key string) (*autopilot.ResolvedRouteTarget, string) {
					selectedKeys = append(selectedKeys, key)
					if !tc.badChannelLimit && key == blockedKey {
						// Apply the cooldown after selection to exercise admission,
						// rather than the scheduler's earlier cooldown check.
						entry := channel.APIKeyConfigs[1]
						scope := keypool.LimiterScopeFor(entry.Key, entry)
						limiter := limiters.GetOrCreateScoped("Messages", 0, scope, keypool.ConfigForCandidate(channel, entry))
						limiter.SetCooldown(time.Now().Add(time.Minute))
					}
					return nil, ""
				},
			}
			if tc.badChannelLimit {
				channelLimiter.SetCooldown(time.Now().Add(time.Minute))
			}

			bodies := []byte(`{"model":"fixture-model","messages":[{"role":"user","content":"hello"}]}`)
			rec := httptest.NewRecorder()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			t.Cleanup(cancel)
			var builtKeys []string
			var handled bool
			var key string
			var failover *FailoverError
			var lastErr error
			runtimeChannel := cfg.GetConfig().Upstream[0]
			registry := telemetry.NewRegistry()
			app := httpbridge.NewApp()
			app.Use(registry.Middleware())
			app.Post("/v1/messages", func(c fiber.Ctx) error {
				handled, key, _, failover, _, lastErr = TryUpstreamWithAllKeys(
					c, &config.EnvConfig{}, cfg, sch, scheduler.ChannelKindMessages, "Messages", mm, &runtimeChannel,
					BuildDefaultURLResults([]string{server.URL}), bodies, nil, false,
					func(upstream *config.UpstreamConfig, failed map[string]bool) (string, error) {
						return cfg.GetNextAPIKey(upstream, failed, "Messages")
					},
					func(c fiber.Ctx, upstream *config.UpstreamConfig, key string) (*http.Request, error) {
						builtKeys = append(builtKeys, key)
						req, err := http.NewRequestWithContext(httpbridge.Request(c).Context(), http.MethodPost, upstream.BaseURL, strings.NewReader(string(bodies)))
						if err == nil {
							req.Header.Set("X-Fixture-Key", key)
						}
						return req, err
					},
					nil, nil, nil,
					func(c fiber.Ctx, resp *http.Response, _ *config.UpstreamConfig, _ string, _ []byte) (*types.Usage, error) {
						defer func() { _ = resp.Body.Close() }()
						return nil, PassthroughResponse(c, resp)
					},
					"fixture-model", "", 0, sch.GetChannelLogStore(scheduler.ChannelKindMessages),
					WithEndpointAttemptPolicy(policy), WithExecutionPin("kh_"+autopilot.KeyHashFromAPIKey(blockedKey), ""),
				)
				return nil
			})
			httpbridge.Handler(app).ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", strings.NewReader(string(bodies))))
			assert.Nil(t, failover)
			if tc.badChannelLimit {
				assert.ErrorIs(t, lastErr, ratelimit.ErrInCooldown)
				assert.Empty(t, builtKeys)
				assert.False(t, handled)
				return
			}
			require.NoError(t, lastErr)
			assert.True(t, handled)
			assert.Equal(t, routeKey, key)
			assert.Equal(t, []string{blockedKey, routeKey}, selectedKeys)
			assert.Equal(t, []string{routeKey}, builtKeys)
			assert.Equal(t, routeKey, rec.Body.String())
			diagnostic, ok := registry.LookupDiagnostic(rec.Header().Get("X-Yunqi-Request-Id"))
			require.True(t, ok)
			require.Len(t, diagnostic.Attempts, 2)
			rejected := diagnostic.Attempts[0]
			assert.Equal(t, diagnosticKeyUID(blockedKey), rejected.KeyUID)
			assert.Equal(t, "gateway", rejected.ErrorSource)
			assert.True(t, slices.ContainsFunc(diagnostic.Events, func(event telemetry.DiagnosticEvent) bool {
				return event.AttemptID == rejected.AttemptID && event.Stage == "limiter" && event.Outcome == "rejected"
			}), "expected a limiter rejection for the selected quota key")
			release, err := channelLimiter.Acquire(ctx, 100*time.Millisecond, time.Now())
			require.NoError(t, err)
			release()
		})
	}
}
