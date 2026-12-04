package common_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/middleware"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/assert"
)

func TestScopedChannelSelectionIntersectsCustomFilterAndCredentialPolicy(t *testing.T) {
	const allowed, excluded, key = "ch_policy_allowed", "ch_policy_excluded", "fixture-entry-credential"
	fixture := newAffinityTestEnv(t, config.Config{Upstream: []config.UpstreamConfig{
		{Name: "excluded", ChannelUID: excluded, BaseURL: "https://excluded.example.test", APIKeys: []string{"fixture-excluded"}, Status: "active", Priority: 1},
		{Name: "allowed", ChannelUID: allowed, BaseURL: "https://allowed.example.test", APIKeys: []string{"fixture-allowed"}, Status: "active", Priority: 2},
	}})
	t.Cleanup(fixture.cleanup)
	env := &config.EnvConfig{ManagedProxyKeyLookup: func(raw string) (config.EntryKey, bool) {
		return config.EntryKey{ID: "fixture-policy", PrincipalID: "fixture-principal", Models: []string{"fixture-model"}, ChannelUIDs: []string{allowed}}, raw == key
	}}
	for _, tc := range []struct {
		name, model string
		mode        string
		status      int
		wantFilter  bool
		wantRoutes  []string
	}{
		{name: "policy removes excluded candidate", model: "fixture-model", status: http.StatusOK, wantFilter: true, wantRoutes: []string{allowed}},
		{name: "custom filter cannot restore unauthorized candidate", model: "fixture-model", mode: "excluded", status: http.StatusServiceUnavailable, wantFilter: true},
		{name: "custom filter error prevents selection", model: "fixture-model", mode: "error", status: http.StatusServiceUnavailable, wantFilter: true},
		{name: "unauthorized model rejected before selection", model: "fixture-denied", status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempted []string
			calledFilter := false
			app := httpbridge.NewApp()
			app.Use(middleware.ProxyAuthMiddleware(env))
			app.Post("/v1/messages", func(c fiber.Ctx) error {
				common.HandleMultiChannelFailoverWithSelectionFilter(c, env, fixture.scheduler, scheduler.ChannelKindMessages,
					"Messages", "fixture-session", tc.model, nil, false, "",
					func(channels []scheduler.ChannelInfo, upstreamFor func(scheduler.ChannelInfo) *config.UpstreamConfig, _ func(scheduler.ChannelInfo, *config.UpstreamConfig) bool) ([]scheduler.ChannelInfo, error) {
						calledFilter = true
						switch tc.mode {
						case "error":
							return nil, errors.New("fixture candidate filter rejected the request")
						case "excluded":
							for _, ch := range channels {
								if cfg := upstreamFor(ch); cfg != nil && cfg.ChannelUID == excluded {
									return []scheduler.ChannelInfo{ch}, nil
								}
							}
							return nil, nil
						default:
							return channels, nil
						}
					},
					func(c fiber.Ctx, selected *scheduler.SelectionResult) common.MultiChannelAttemptResult {
						attempted = append(attempted, selected.Route.ChannelUID)
						httpbridge.Text(c, http.StatusOK, "fixture route allowed")
						return common.MultiChannelAttemptResult{Route: selected.Route, Attempted: true, Handled: true}
					}, nil, nil)
				return nil
			})
			record := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			request.Header.Set("Authorization", "Bearer "+key)
			httpbridge.Handler(app).ServeHTTP(record, request)
			assert.Equal(t, tc.status, record.Code)
			assert.Equal(t, tc.wantFilter, calledFilter)
			assert.Equal(t, tc.wantRoutes, attempted)
		})
	}
}
