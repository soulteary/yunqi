package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/entrybudget"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/telemetry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProxyBudgetMiddlewareSkipsUnmeteredRoutesAndUnconfiguredPrincipals(t *testing.T) {
	manager := newBudgetMiddlewareConfig(t,
		entrybudget.Policy{PrincipalID: "fixture", LimitNanoUSD: 1000, RequestCapNanoUSD: 100},
		entrybudget.Policy{PrincipalID: "disabled", LimitNanoUSD: 1000, RequestCapNanoUSD: 100, Disabled: true},
	)
	for _, tc := range []struct {
		method, path, principal string
		configured              bool
	}{
		{http.MethodGet, "/v1/budget", "principal:fixture", true},
		{http.MethodPost, "/v1/quote", "principal:fixture", true},
		{http.MethodPost, "/v1/messages/count_tokens", "principal:fixture", true},
		{http.MethodPost, "/v1/alpha/session", "principal:fixture", true},
		{http.MethodPost, "/v1/messages", "principal:fixture", false},
		{http.MethodPost, "/v1/messages", "principal:disabled", true},
		{http.MethodPost, "/v1/messages", "key:fixture", true},
	} {
		t.Run(tc.method+" "+tc.path+" "+tc.principal, func(t *testing.T) {
			var cfg *config.ConfigManager
			if tc.configured {
				cfg = manager
			}
			got := runBudgetMiddlewareRequest(t, &config.EnvConfig{}, cfg, tc.method, tc.path, tc.principal, false, func(c fiber.Ctx) error {
				ctx := httpbridge.Request(c).Context()
				assert.Nil(t, entrybudget.FromContext(ctx))
				assert.Nil(t, BudgetConfigManager(ctx))
				httpbridge.Text(c, http.StatusOK, "fixture route executed")
				return nil
			})
			require.Equal(t, http.StatusOK, got.Code, got.Body.String())
			assert.Equal(t, "fixture route executed", got.Body.String())
		})
	}
}

func TestProxyBudgetMiddlewareRejectsUnavailableLedger(t *testing.T) {
	cm := newBudgetMiddlewareConfig(t, entrybudget.Policy{PrincipalID: "fixture", LimitNanoUSD: 1000, RequestCapNanoUSD: 100})
	closed := entrybudget.NewManager(filepath.Join(t.TempDir(), "budget.sqlite"))
	require.NoError(t, closed.Close())
	for _, tc := range []struct {
		name    string
		manager *entrybudget.Manager
	}{
		{"missing manager", nil},
		{"closed ledger", closed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runBudgetMiddlewareRequest(t, &config.EnvConfig{BudgetManager: tc.manager}, cm, http.MethodPost, "/v1/messages", "principal:fixture", false,
				func(c fiber.Ctx) error {
					t.Fatal("ledger refusal reached downstream")
					return nil
				})
			require.Equal(t, http.StatusServiceUnavailable, got.Code, got.Body.String())
			assert.JSONEq(t, `{"error":"entry_budget_unavailable"}`, got.Body.String())
		})
	}
}

func TestProxyBudgetMiddlewareAttachesScopedSessionAndRequestIdentity(t *testing.T) {
	cm := newBudgetMiddlewareConfig(t, entrybudget.Policy{PrincipalID: "fixture", LimitNanoUSD: 1000, RequestCapNanoUSD: 100})
	manager := entrybudget.NewManager(filepath.Join(t.TempDir(), "budget.sqlite"))
	t.Cleanup(func() { assert.NoError(t, manager.Close()) })
	for _, tc := range []struct {
		name       string
		diagnostic bool
	}{
		{"generated identity", false},
		{"diagnostic identity", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runBudgetMiddlewareRequest(t, &config.EnvConfig{BudgetManager: manager}, cm, http.MethodPost, "/v1/messages", "principal:fixture", tc.diagnostic,
				func(c fiber.Ctx) error {
					ctx := httpbridge.Request(c).Context()
					session := entrybudget.FromContext(ctx)
					require.NotNil(t, session)
					assert.Equal(t, "fixture", session.Policy.PrincipalID)
					assert.Same(t, cm, BudgetConfigManager(ctx))
					id, ok := httpbridge.Value(c, "entryBudgetRequestID")
					require.True(t, ok)
					assert.Equal(t, session.ID, id)
					if tc.diagnostic {
						assert.Equal(t, telemetry.DiagnosticRequestID(ctx), session.ID)
						assert.NotEmpty(t, session.ID)
					} else {
						assert.Regexp(t, `^req_[a-f0-9]{32}$`, session.ID)
					}
					httpbridge.Text(c, http.StatusOK, "fixture request admitted")
					return nil
				})
			require.Equal(t, http.StatusOK, got.Code, got.Body.String())
			assert.Equal(t, "fixture request admitted", got.Body.String())
		})
	}
}

func newBudgetMiddlewareConfig(t *testing.T, policies ...entrybudget.Policy) *config.ConfigManager {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	body, err := json.Marshal(config.Config{PrincipalBudgets: policies})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, body, 0o600))
	cm, err := config.NewConfigManager(path, "")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cm.Close()) })
	return cm
}

func runBudgetMiddlewareRequest(t *testing.T, env *config.EnvConfig, cm *config.ConfigManager, method, path, principal string,
	diagnostics bool, next fiber.Handler,
) *httptest.ResponseRecorder {
	t.Helper()
	app := httpbridge.NewApp()
	if diagnostics {
		app.Use(telemetry.NewRegistry().Middleware())
	}
	app.Use(func(c fiber.Ctx) error {
		httpbridge.SetValue(c, ContextKeyPrincipalID, principal)
		return c.Next()
	})
	app.Use(ProxyBudgetMiddleware(env, cm))
	if method == http.MethodGet {
		app.Get(path, next)
	} else {
		app.Post(path, next)
	}
	recorder := httptest.NewRecorder()
	httpbridge.Handler(app).ServeHTTP(recorder, httptest.NewRequest(method, path, nil))
	return recorder
}
