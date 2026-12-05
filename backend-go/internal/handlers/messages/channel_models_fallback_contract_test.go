package messages

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestChannelModelsFallsBackFromQualifiedEndpointWithConfiguredHeaders(t *testing.T) {
	var mu sync.Mutex
	var paths, credentials, custom []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		mu.Lock()
		paths = append(paths, request.URL.Path)
		credentials = append(credentials, request.Header.Get("X-Api-Key"))
		custom = append(custom, request.Header.Get("X-Fixture-Catalog"))
		mu.Unlock()
		if request.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"data":[{"id":"fixture-model"}]}`)
			return
		}
		http.NotFound(w, request)
	}))
	t.Cleanup(server.Close)
	cm := setupTestConfigManager(t, []config.UpstreamConfig{{
		Name: "fixture", BaseURL: server.URL + "/anthropic", ServiceType: "claude", APIKeys: []string{"fixture-key"},
	}})
	response := postModels(t, newModelsRouter(cm), "0", GetModelsRequest{
		Key: "fixture-key", AuthHeader: "x-api-key", CustomHeaders: map[string]string{"X-Fixture-Catalog": "test"},
	})
	require.Equal(t, http.StatusOK, response.Code)
	require.JSONEq(t, `{"data":[{"id":"fixture-model"}],"statusCode":200}`, response.Body.String())
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{"/anthropic/v1/models", "/v1/models"}, paths)
	require.Equal(t, []string{"fixture-key", "fixture-key"}, credentials)
	require.Equal(t, []string{"test", "test"}, custom)
}

func TestChannelModelsDoesNotRetryPermissionErrorsAndReportsIncompleteResponses(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status, calls int
		truncated     bool
	}{
		{"permission denied", http.StatusForbidden, 1, false},
		{"both response bodies truncated", http.StatusBadGateway, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				if tc.truncated {
					w.Header().Set("Content-Length", "128")
					_, _ = io.WriteString(w, `{}`)
					return
				}
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"error":"fixture permission denied"}`)
			}))
			t.Cleanup(server.Close)
			cm := setupTestConfigManager(t, []config.UpstreamConfig{{Name: "fixture", BaseURL: server.URL + "/anthropic", APIKeys: []string{"fixture-key"}}})
			response := postModels(t, newModelsRouter(cm), "0", GetModelsRequest{Key: "fixture-key"})
			require.Equal(t, tc.status, response.Code)
			require.EqualValues(t, tc.calls, hits.Load())
			if tc.truncated {
				require.Contains(t, response.Body.String(), "Failed to fetch models")
				return
			}
			require.JSONEq(t, `{"error":"fixture permission denied"}`, response.Body.String())
		})
	}
}

func TestChannelModelsReturnsBuiltinVolcenginePlanCatalogWithoutControlCredentials(t *testing.T) {
	cm := setupTestConfigManager(t, []config.UpstreamConfig{{
		Name: "fixture-plan", BaseURL: "https://ark.cn-beijing.volces.com/api/plan", ServiceType: "claude", APIKeys: []string{"fixture-inference-key"},
	}})
	response := postModels(t, newModelsRouter(cm), "0", GetModelsRequest{Key: "fixture-inference-key"})
	require.Equal(t, http.StatusOK, response.Code)
	var responseBody struct {
		StatusCode int `json:"statusCode"`
		Data       []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &responseBody))
	require.Equal(t, http.StatusOK, responseBody.StatusCode)
	ids := make([]string, 0, len(responseBody.Data))
	for _, entry := range responseBody.Data {
		ids = append(ids, entry.ID)
	}
	require.NotEmpty(t, ids)
	require.Equal(t, config.VolcengineAgentPlanModelIDs(), ids)
}

func TestChannelModelsRejectsInvalidOutboundConfigurationBeforeSending(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(server.Close)
	cm := setupTestConfigManager(t, []config.UpstreamConfig{{Name: "fixture", BaseURL: server.URL, APIKeys: []string{"fixture-key"}}})
	response := postModels(t, newModelsRouter(cm), "0", GetModelsRequest{
		Key: "fixture-key", OutboundNetwork: config.OutboundNetworkPatch{Set: true, Value: &config.OutboundNetworkConfig{ProxyMode: "proxy"}},
	})
	require.Equal(t, http.StatusServiceUnavailable, response.Code)
	require.Contains(t, response.Body.String(), "network_egress_unavailable")
	require.Zero(t, hits.Load())
}
