package handlers

import (
	"embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

//go:embed frontend/dist
var frontendContractAssets embed.FS

func TestFrontendRoutesSeparateAssetsApplicationRoutesAndAPIErrors(t *testing.T) {
	app := httpbridge.NewApp()
	ServeFrontend(app, frontendContractAssets, &config.EnvConfig{UILanguage: "en"})
	handler := httpbridge.Handler(app)
	for _, tt := range []struct {
		method, path string
		status       int
		mime, marker string
	}{
		{http.MethodGet, "/", http.StatusOK, "text/html", "Embedded app shell"},
		{http.MethodGet, "/settings/budgets", http.StatusOK, "text/html", "Embedded app shell"},
		{http.MethodGet, "/api-docs", http.StatusOK, "text/html", "Embedded app shell"},
		{http.MethodGet, "/fixtures/unknown", http.StatusOK, "text/html", "Embedded app shell"},
		{http.MethodGet, "/fixture.json", http.StatusOK, "application/json", `{"frontendFixture":true}`},
		{http.MethodGet, "/assets/fixture.js", http.StatusOK, "application/javascript", "window.frontendFixtureLoaded"},
		{http.MethodHead, "/assets/fixture.js", http.StatusOK, "application/javascript", ""},
		{http.MethodGet, "/assets/missing.js", http.StatusNotFound, "", ""},
	} {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			res := requestObserverRoute(handler, tt.method, tt.path)
			require.Equal(t, tt.status, res.Code, res.Body.String())
			if tt.mime != "" {
				require.Contains(t, res.Header().Get("Content-Type"), tt.mime)
			}
			if tt.marker != "" {
				require.Contains(t, res.Body.String(), tt.marker)
			}
			if tt.mime == "text/html" {
				require.Contains(t, res.Body.String(), `__CCX_RUNTIME_CONFIG__={uiLanguage:"en"}`)
			} else {
				require.NotContains(t, res.Body.String(), "Embedded app shell")
			}
		})
	}
	for _, path := range []string{"/api", "/admin/missing", "/v1/messages", "/v1beta/missing"} {
		res := requestObserverRoute(handler, http.MethodGet, path)
		require.Equal(t, http.StatusNotFound, res.Code, res.Body.String())
		require.Contains(t, res.Header().Get("Content-Type"), "application/json")
		var payload struct{ Error, Path string }
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &payload))
		require.Equal(t, "API endpoint not found", payload.Error)
		require.Equal(t, path, payload.Path)
	}
}

func TestFrontendMissingBuildReportsUnavailableAndPreservesAPIErrors(t *testing.T) {
	app := httpbridge.NewApp()
	ServeFrontend(app, embed.FS{}, &config.EnvConfig{})
	handler := httpbridge.Handler(app)
	for _, path := range []string{"/", "/settings"} {
		res := requestObserverRoute(handler, http.MethodGet, path)
		require.Equal(t, http.StatusServiceUnavailable, res.Code, res.Body.String())
		require.Contains(t, res.Body.String(), "ENABLE_WEB_UI=false")
	}
	res := requestObserverRoute(handler, http.MethodGet, "/api/missing")
	require.Equal(t, http.StatusNotFound, res.Code, res.Body.String())
	require.Contains(t, res.Body.String(), "API endpoint not found")
	require.Equal(t, `<script>window.__CCX_RUNTIME_CONFIG__={uiLanguage:"en"};</script><main>fixture</main>`,
		string(injectRuntimeConfig([]byte(`<main>fixture</main>`), &config.EnvConfig{UILanguage: "en"})))
}

func TestFrontendContentTypesFollowAssetExtension(t *testing.T) {
	for _, tt := range []struct{ name, mime string }{
		{"", "text/html; charset=utf-8"}, {"index.html", "text/html; charset=utf-8"}, {"assets/main.css", "text/css; charset=utf-8"},
		{"assets/logo.png", "image/png"}, {"assets/photo.jpg", "image/jpeg"}, {"assets/photo.jpeg", "image/jpeg"},
		{"assets/animation.gif", "image/gif"}, {"assets/icon.svg", "image/svg+xml"}, {"assets/favicon.ico", "image/x-icon"},
		{"assets/text.woff", "font/woff"}, {"assets/text.woff2", "font/woff2"}, {"assets/text.ttf", "font/ttf"},
		{"assets/text.eot", "application/vnd.ms-fontobject"}, {"dir.with-dot/resource", "application/octet-stream"},
	} {
		require.Equal(t, tt.mime, getContentType(tt.name), tt.name)
	}
}

func requestObserverRoute(handler http.Handler, method, path string) *httptest.ResponseRecorder {
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, httptest.NewRequest(method, path, nil))
	return res
}
