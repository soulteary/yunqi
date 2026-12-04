package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/nativeoidc"
	"github.com/stretchr/testify/require"
)

func TestNativeOIDCRoutesReportDisabledOrUnavailableLogin(t *testing.T) {
	for _, tt := range []struct {
		name     string
		enableUI bool
		status   int
	}{
		{"disabled UI", false, http.StatusNotFound},
		{"invalid provider configuration", true, http.StatusServiceUnavailable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			app := httpbridge.NewApp()
			RegisterNativeOIDCRoutes(app, &config.EnvConfig{EnableWebUI: tt.enableUI, NativeOIDCIssuer: "http://invalid-idp.invalid"})
			for _, path := range []string{"/auth/oidc/login", "/auth/oidc/callback?state=fixture&code=fixture"} {
				res := httptest.NewRecorder()
				httpbridge.Handler(app).ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
				require.Equal(t, tt.status, res.Code, res.Body.String())
				require.JSONEq(t, `{"error":"oidc_login_failed"}`, res.Body.String())
				require.Equal(t, "no-store", res.Header().Get("Cache-Control"))
				require.Empty(t, res.Result().Cookies())
			}
		})
	}
}

func TestNativeOIDCCallbackRejectsInvalidFlowAndReportsPolicyChanges(t *testing.T) {
	env := &config.EnvConfig{
		EnableWebUI: true, NativeOIDCIssuer: "https://fixture-idp.invalid", NativeOIDCClientID: "fixture-client",
		NativeOIDCRedirectURL: "https://fixture-console.invalid/auth/oidc/callback", NativeOIDCRequiredAMR: "mfa",
		IdentityProxyConfigLookup: func() config.IdentityProxyConfig { return config.IdentityProxyConfig{} },
	}
	app := httpbridge.NewApp()
	RegisterNativeOIDCRoutes(app, env)
	manager, ok := env.NativeIdentity.(*nativeoidc.Manager)
	require.True(t, ok)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	handler := httpbridge.Handler(app)
	for _, tt := range []struct {
		query  string
		cookie bool
	}{
		{"?state=fixture&state=duplicate&code=fixture-code", false},
		{"?state=fixture&code=fixture-code", false},
		{"?state=fixture&code=fixture-code&error=access_denied", false},
		{"?state=fixture&code=fixture-code", true},
	} {
		req := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback"+tt.query, nil)
		if tt.cookie {
			req.AddCookie(&http.Cookie{Name: nativeoidc.FlowCookieName, Value: "invalid-fixture-session"})
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		require.Equal(t, http.StatusUnauthorized, res.Code, res.Body.String())
		require.JSONEq(t, `{"error":"oidc_login_failed"}`, res.Body.String())
		require.Equal(t, "no-store", res.Header().Get("Cache-Control"))
		require.NotContains(t, res.Body.String(), "fixture-code")
		cookies := res.Result().Cookies()
		if tt.cookie {
			require.Len(t, cookies, 1)
			require.Equal(t, nativeoidc.FlowCookieName, cookies[0].Name)
			require.Negative(t, cookies[0].MaxAge)
			require.True(t, cookies[0].Secure)
			require.True(t, cookies[0].HttpOnly)
		} else {
			require.Empty(t, cookies)
		}
	}

	// A changed policy must fail closed before discovery or exchange. No IdP
	// connection is needed to exercise this transition.
	env.NativeOIDCRequiredAMR = "new-required-assurance"
	for _, path := range []string{"/auth/oidc/login", "/auth/oidc/callback?state=" + strings.Repeat("x", 43) + "&code=fixture-code"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: nativeoidc.FlowCookieName, Value: strings.Repeat("a", 43)})
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		require.Equal(t, http.StatusServiceUnavailable, res.Code, res.Body.String())
		require.Equal(t, "no-store", res.Header().Get("Cache-Control"))
		require.Empty(t, res.Header().Get("Location"))
		for _, item := range res.Result().Cookies() {
			require.NotEqual(t, nativeoidc.CookieName, item.Name)
		}
	}
}
