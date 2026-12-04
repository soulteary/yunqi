package common

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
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
			if tc.badChannelLimit {
				channelLimiter.SetCooldown(time.Now().Add(time.Minute))
			} else {
				entry := channel.APIKeyConfigs[1]
				scope := keypool.LimiterScopeFor(entry.Key, entry)
				limiter := limiters.GetOrCreateScoped("Messages", 0, scope, keypool.ConfigForCandidate(channel, entry))
				limiter.SetCooldown(time.Now().Add(time.Minute))
			}

			bodies := []byte(`{"model":"fixture-model","messages":[{"role":"user","content":"hello"}]}`)
			rec := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(rec)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			t.Cleanup(cancel)
			httpbridge.SetRequest(c, httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", strings.NewReader(string(bodies))))
			builtKeys := []string{}
			runtimeChannel := cfg.GetConfig().Upstream[0]
			handled, key, _, failover, _, err := TryUpstreamWithAllKeys(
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
				WithExecutionPin("kh_"+autopilot.KeyHashFromAPIKey(blockedKey), ""),
			)
			assert.Nil(t, failover)
			if tc.badChannelLimit {
				assert.ErrorIs(t, err, ratelimit.ErrInCooldown)
				assert.Empty(t, builtKeys)
				assert.False(t, handled)
				return
			}
			require.NoError(t, err)
			assert.True(t, handled)
			assert.Equal(t, routeKey, key)
			assert.Equal(t, []string{routeKey}, builtKeys)
			assert.Equal(t, routeKey, rec.Body.String())
			release, err := channelLimiter.Acquire(ctx, 100*time.Millisecond, time.Now())
			require.NoError(t, err)
			release()
		})
	}
}
