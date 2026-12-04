package common

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/entrybudget"
	"github.com/soulteary/yunqi/internal/entrylease"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/racing"
	"github.com/soulteary/yunqi/internal/requestscope"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpstreamFailoverKeepsAdmissionAndRacingOutcomesOutOfCredentialFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		kind     string
		wantErr  error
		contacts int32
	}{
		{name: "local pricing rejection before send", kind: "pricing", wantErr: entrybudget.ErrPricing},
		{name: "resource expires during response handling", kind: "lease", wantErr: entrylease.ErrLeaseLost, contacts: 1},
		{name: "branch superseded after provider response", kind: "race", wantErr: racing.ErrRacingSuperseded, contacts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const firstKey, model = "fixture-primary", "fixture-unpriced"
			var upstreamCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				upstreamCalls.Add(1)
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			t.Cleanup(server.Close)
			cfg, sch, mm, cleanup := newTestFailoverDependencies(t, config.UpstreamConfig{
				Name: "fixture", ChannelUID: "fixture-outcome", Status: "active", ServiceType: "openai", BaseURL: server.URL,
				APIKeys: []string{firstKey, "fixture-backup"},
			})
			t.Cleanup(cleanup)
			channel := cfg.GetConfig().Upstream[0]
			store := sch.GetChannelLogStore(scheduler.ChannelKindMessages)
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			ctx := context.Background()
			resource := requestscope.New(nil)
			t.Cleanup(resource.ParentDone)
			if tc.kind == "pricing" {
				manager := entrybudget.NewManager(filepath.Join(t.TempDir(), "fixture.db"))
				t.Cleanup(func() { _ = manager.Close() })
				policy := entrybudget.Policy{PrincipalID: "fixture", Period: "lifetime", LimitNanoUSD: 1_000_000, RequestCapNanoUSD: 1_000_000}
				session, err := manager.Start(ctx, policy, "fixture-request")
				require.NoError(t, err)
				t.Cleanup(session.ParentDone)
				ctx = entrybudget.WithSession(ctx, session)
			} else if tc.kind == "lease" {
				ctx = requestscope.WithSource(ctx, resource)
			}
			body := []byte(`{"model":"fixture-unpriced","max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`)
			httpbridge.SetRequest(c, httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", bytes.NewReader(body)))
			var failedURLs []string
			var builtKeys []string
			handled, key, _, failover, _, err := TryUpstreamWithAllKeys(
				c, &config.EnvConfig{}, cfg, sch, scheduler.ChannelKindMessages, "Messages", mm, &channel,
				BuildDefaultURLResults([]string{server.URL}), body, nil, false,
				func(upstream *config.UpstreamConfig, failed map[string]bool) (string, error) {
					return cfg.GetNextAPIKey(upstream, failed, "Messages")
				},
				func(c fiber.Ctx, upstream *config.UpstreamConfig, key string) (*http.Request, error) {
					builtKeys = append(builtKeys, key)
					return http.NewRequestWithContext(httpbridge.Request(c).Context(), http.MethodPost, upstream.BaseURL+"/v1/chat/completions", bytes.NewReader(body))
				},
				nil, func(url string) { failedURLs = append(failedURLs, url) }, nil,
				func(c fiber.Ctx, response *http.Response, _ *config.UpstreamConfig, _ string, _ []byte) (*types.Usage, error) {
					defer func() { _ = response.Body.Close() }()
					if tc.kind == "lease" {
						resource.Cancel(entrylease.ErrLeaseLost)
						return nil, context.Canceled
					}
					gate := racing.NewGate()
					gate.ClaimBy(0)
					setBranchContext(c, gate, racing.RoleShadow, 1)
					return nil, racing.ErrRacingSuperseded
				},
				model, "", 0, store,
			)
			require.ErrorIs(t, err, tc.wantErr)
			assert.Equal(t, tc.kind == "lease", handled)
			assert.Nil(t, failover)
			assert.Empty(t, key)
			assert.Equal(t, tc.contacts, upstreamCalls.Load())
			assert.Equal(t, []string{firstKey}, builtKeys)
			assert.Empty(t, failedURLs)
			service := scheduler.NormalizedMetricsServiceType(scheduler.ChannelKindMessages, channel.ServiceType)
			assert.Equal(t, metrics.CircuitStateClosed, mm.GetKeyCircuitState(server.URL, firstKey, service))
			logs := store.Get(metrics.GenerateMetricsIdentityKey(server.URL, firstKey, service))
			require.Len(t, logs, 1)
			require.NotNil(t, logs[0].CompletedAt)
			if tc.kind == "race" {
				assert.Equal(t, metrics.RacingStatusLost, logs[0].RacingStatus)
				assert.Equal(t, metrics.StatusRacingLost, logs[0].Status)
			} else {
				assert.Equal(t, "gateway", logs[0].ErrorSource)
			}
			if tc.kind == "lease" {
				assert.Equal(t, http.StatusServiceUnavailable, recorder.Code)
				assert.Contains(t, recorder.Body.String(), "proxy_shared_admission_unavailable")
			} else {
				assert.Empty(t, recorder.Body.String())
			}
		})
	}
}
