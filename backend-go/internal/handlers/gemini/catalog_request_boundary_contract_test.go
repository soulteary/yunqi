package gemini

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGeminiTemporaryCatalogUsesRequestedEndpointAndAuth(t *testing.T) {
	var queries atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries.Add(1)
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/custom/v1beta/models", r.URL.Path)
		assert.Equal(t, "Bearer fixture-temporary-key", r.Header.Get("Authorization"))
		assert.Empty(t, r.Header.Get("X-Goog-Api-Key"))
		if r.Header.Get("X-Fixture-Response") == "malformed" {
			_, _ = io.WriteString(w, `{"models":`)
			return
		}
		_, _ = io.WriteString(w, `{"models":[{"name":"models/fixture-temporary-model"}]}`)
	}))
	t.Cleanup(upstream.Close)
	manager := setupGeminiConfigManager(t, nil)
	app := httpbridge.NewApp()
	app.Post("/fixture/catalog/:id", GetChannelModels(manager))
	handler := httpbridge.Handler(app)
	for _, tc := range []struct{ name, source, want string }{
		{"valid models", "models", `{"object":"list","data":[{"id":"fixture-temporary-model","object":"model"}],"statusCode":200}`},
		{"malformed upstream JSON", "malformed", `{"models":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := fmt.Sprintf(`{"baseUrl":%q,"key":"fixture-temporary-key","authHeader":"bearer","insecureSkipVerify":false,`+
				`"proxyPreferDirect":true,"customHeaders":{"X-Fixture-Response":%q}}`, upstream.URL+"/custom", tc.source)
			recorder := performGeminiCatalogBoundaryRequest(handler, args)
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			if tc.source == "malformed" {
				assert.Equal(t, tc.want, recorder.Body.String())
			} else {
				assert.JSONEq(t, tc.want, recorder.Body.String())
			}
		})
	}
	assert.EqualValues(t, 2, queries.Load())
}

func TestGeminiCatalogRejectsInvalidEndpointsAndEgressBeforeConnecting(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid catalog request reached fixture provider")
	}))
	t.Cleanup(server.Close)
	manager := setupGeminiConfigManager(t, []config.UpstreamConfig{{Name: "fixture-catalog", ServiceType: "gemini", BaseURL: server.URL,
		APIKeys: []string{"fixture-key"}}})
	app := httpbridge.NewApp()
	app.Post("/fixture/catalog/:id", GetChannelModels(manager))
	handler := httpbridge.Handler(app)
	for _, tc := range []struct {
		name, arguments, detail string
		status                  int
	}{
		{"unsupported URL scheme", `{"baseUrl":"file:///fixture","key":"fixture-key"}`, "baseUrl", http.StatusBadRequest},
		{"unavailable interface", `{"key":"fixture-key","outboundNetwork":{"mode":"interface","interfaceName":"fixture-missing-network-interface"}}`,
			"network_egress_unavailable", http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := performGeminiCatalogBoundaryRequest(handler, tc.arguments)
			require.Equal(t, tc.status, recorder.Code, recorder.Body.String())
			assert.Contains(t, recorder.Body.String(), tc.detail)
		})
	}
}

func performGeminiCatalogBoundaryRequest(handler http.Handler, arguments string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/fixture/catalog/0", strings.NewReader(arguments))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}
