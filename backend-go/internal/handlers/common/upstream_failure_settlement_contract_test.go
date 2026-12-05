package common

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpstreamCredentialFailurePersistsOnlyTheAffectedScope(t *testing.T) {
	const model = "fixture-model"
	cases := []struct {
		name, errorBody  string
		status           int
		models           []string
		wantKeyDisabled  bool
		wantModelBlocked bool
	}{
		{
			name: "balance failure for one of several models", status: http.StatusPaymentRequired,
			errorBody: `{"error":{"code":"insufficient_balance","message":"insufficient balance"}}`,
			models:    []string{model, "fixture-other-model"}, wantModelBlocked: true,
		},
		{
			name: "balance failure exhausts the complete allowlist", status: http.StatusPaymentRequired,
			errorBody: `{"error":{"code":"insufficient_balance","message":"insufficient balance"}}`,
			models:    []string{model}, wantKeyDisabled: true,
		},
		{
			name: "credentials rejected by the upstream account", status: http.StatusUnauthorized,
			errorBody: `{"error":{"type":"authentication_error","message":"invalid api key"}}`,
			models:    []string{model, "fixture-other-model"}, wantKeyDisabled: true,
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			const failingKey = "fixture-unavailable"
			const workingKey = "fixture-healthy"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Header.Get("Authorization") == "Bearer "+failingKey {
					w.WriteHeader(tt.status)
					_, _ = io.WriteString(w, tt.errorBody)
					return
				}
				if r.Header.Get("Authorization") != "Bearer "+workingKey {
					t.Error("unexpected fixture credential")
				}
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			t.Cleanup(server.Close)

			cfg, sch, mm, cleanup := newTestFailoverDependencies(t, config.UpstreamConfig{
				Name: "fixture", Status: "active", ServiceType: "openai", BaseURL: server.URL,
				APIKeys: []string{failingKey, workingKey}, SupportedModels: tt.models,
			})
			t.Cleanup(cleanup)
			cfg.CloseWatcher()
			upstream := cfg.GetConfig().Upstream[0]
			body := `{"model":"fixture-model","messages":[]}`
			c, _ := httpbridge.TestContext(httptest.NewRecorder())
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)))
			handled, selected, _, failover, _, err := TryUpstreamWithAllKeys(
				c, &config.EnvConfig{}, cfg, sch, scheduler.ChannelKindMessages, "Messages", mm, &upstream,
				BuildDefaultURLResults([]string{server.URL}), []byte(body), nil, false,
				func(_ *config.UpstreamConfig, failed map[string]bool) (string, error) {
					if failed[failingKey] {
						return workingKey, nil
					}
					return failingKey, nil
				},
				func(c fiber.Ctx, upstream *config.UpstreamConfig, key string) (*http.Request, error) {
					req, err := http.NewRequestWithContext(httpbridge.Request(c).Context(), http.MethodPost, upstream.BaseURL, strings.NewReader(body))
					if err != nil {
						return nil, err
					}
					req.Header.Set("Authorization", "Bearer "+key)
					return req, nil
				},
				nil, nil, nil,
				func(c fiber.Ctx, resp *http.Response, _ *config.UpstreamConfig, _ string, _ []byte) (*types.Usage, error) {
					defer func() { _ = resp.Body.Close() }()
					return nil, PassthroughResponse(c, resp)
				},
				model, "", 0, sch.GetChannelLogStore(scheduler.ChannelKindMessages),
			)
			require.NoError(t, err)
			require.True(t, handled)
			assert.Nil(t, failover)
			assert.Equal(t, workingKey, selected)

			saved := cfg.GetConfig().Upstream[0]
			assert.Contains(t, saved.APIKeys, workingKey)
			if tt.wantKeyDisabled {
				require.Len(t, saved.DisabledAPIKeys, 1)
				assert.Equal(t, failingKey, saved.DisabledAPIKeys[0].Key)
				assert.NotContains(t, saved.APIKeys, failingKey)
				return
			}
			assert.Empty(t, saved.DisabledAPIKeys)
			assert.Contains(t, saved.APIKeys, failingKey)
			assert.Equal(t, tt.wantModelBlocked, cfg.IsKeyModelDisabled("Messages", 0, failingKey, model))
			assert.False(t, cfg.IsKeyModelDisabled("Messages", 0, failingKey, "fixture-other-model"))
			assert.False(t, cfg.IsKeyModelDisabled("Messages", 0, workingKey, model))
		})
	}
}
