package messages

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestModelDetailFallsBackPastInvalidImportedMetadata(t *testing.T) {
	for _, tc := range []struct {
		name, messageProviderResponse string
		enableFallback                bool
		wantStatus                    int
	}{
		{name: "malformed imported detail", messageProviderResponse: "{", enableFallback: true, wantStatus: http.StatusOK},
		{name: "unapproved imported detail", messageProviderResponse: `{"id":"unapproved"}`, enableFallback: true, wantStatus: http.StatusOK},
		{name: "no approved provider detail", messageProviderResponse: `{"id":"unapproved"}`, wantStatus: http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var primaryCalls, fallbackCalls atomic.Int32
			primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				primaryCalls.Add(1)
				assert.Equal(t, "/v1/models/fixture-raw", r.URL.Path)
				_, _ = io.WriteString(w, tc.messageProviderResponse)
			}))
			t.Cleanup(primary.Close)
			fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fallbackCalls.Add(1)
				assert.Equal(t, "/v1/models/fixture-raw", r.URL.Path)
				_, _ = io.WriteString(w, `{"name":"models/fixture-raw"}`)
			}))
			t.Cleanup(fallback.Close)
			imports := &config.ModelImportState{
				Policy: config.ModelImportPolicy{Enabled: true},
				Approved: []config.ImportedModel{{
					ID: "fixture-public", UpstreamID: "fixture-raw",
					Endpoints: []config.ModelEndpointMetadata{{Type: "chat", Source: "probe", Verified: true}},
				}},
			}
			cfg := config.Config{Upstream: []config.UpstreamConfig{{
				Name: "fixture-messages", BaseURL: primary.URL, Status: "active", APIKeys: []string{"fixture-messages-key"},
				ServiceType: "claude", ModelImport: imports,
			}}}
			if tc.enableFallback {
				cfg.ChatUpstream = []config.UpstreamConfig{{
					Name: "fixture-chat", BaseURL: fallback.URL, Status: "active", APIKeys: []string{"fixture-chat-key"},
					ServiceType: "openai", ModelImport: imports,
				}}
			}
			manager := setupModelsConfigManager(t, cfg)
			router := newModelsRouterForAggregate(&config.EnvConfig{ProxyAccessKey: "fixture-proxy-key"}, manager, newModelsTestScheduler(manager))
			request := httptest.NewRequest(http.MethodGet, "/v1/models/fixture-public", nil)
			request.Header.Set("Authorization", "Bearer fixture-proxy-key")
			got := httptest.NewRecorder()
			httpbridge.Handler(router).ServeHTTP(got, request)
			require.Equal(t, tc.wantStatus, got.Code, got.Body.String())
			assert.EqualValues(t, 1, primaryCalls.Load())
			if !tc.enableFallback {
				assert.Zero(t, fallbackCalls.Load())
				assert.JSONEq(t, `{"error":{"type":"not_found_error","message":"model not found"}}`, got.Body.String())
				return
			}
			assert.EqualValues(t, 1, fallbackCalls.Load())
			var detail ModelEntry
			require.NoError(t, json.Unmarshal(got.Body.Bytes(), &detail))
			assert.Equal(t, "fixture-public", detail.ID)
			assert.Equal(t, []string{"chat"}, detail.SupportedEndpointTypes)
			assert.Equal(t, imports.Approved[0].Endpoints, detail.EndpointMetadata)
		})
	}
}

func TestModelDetailRequiresAuthenticationAndAnID(t *testing.T) {
	manager := setupModelsConfigManager(t, config.Config{})
	router := httpbridge.NewApp()
	env := &config.EnvConfig{ProxyAccessKey: "fixture-proxy-key"}
	router.Get("/v1/models", ModelsDetailHandler(env, manager, newModelsTestScheduler(manager)))
	for _, tc := range []struct {
		name, key string
		status    int
	}{
		{name: "missing credentials", status: http.StatusUnauthorized},
		{name: "missing model", key: "fixture-proxy-key", status: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
			if tc.key != "" {
				request.Header.Set("Authorization", "Bearer "+tc.key)
			}
			got := httptest.NewRecorder()
			httpbridge.Handler(router).ServeHTTP(got, request)
			assert.Equal(t, tc.status, got.Code, got.Body.String())
			if tc.status == http.StatusBadRequest {
				assert.JSONEq(t, `{"error":{"type":"invalid_request_error","message":"model id is required"}}`, got.Body.String())
			}
		})
	}
}
