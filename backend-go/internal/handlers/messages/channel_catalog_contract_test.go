package messages

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChannelCatalogRetriesCompatiblePathAndStopsOnDenial(t *testing.T) {
	const modelList = `{"data":[{"id":"fixture-model"}]}`
	const errorPayload = `{"error":"fixture upstream rejected catalog"}`
	for _, tc := range []struct {
		name         string
		firstStatus  int
		secondStatus int
		wantStatus   int
		wantPaths    []string
	}{
		{name: "compatible path fallback", firstStatus: 404, secondStatus: 200, wantStatus: 200, wantPaths: []string{"/claude/v1/models", "/v1/models"}},
		{name: "forbidden stops fallback", firstStatus: 403, wantStatus: 403, wantPaths: []string{"/claude/v1/models"}},
		{name: "last provider response", firstStatus: 404, secondStatus: 429, wantStatus: 429, wantPaths: []string{"/claude/v1/models", "/v1/models"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var paths []string
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				paths = append(paths, r.URL.Path)
				mu.Unlock()
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "fixture-entry-token", r.Header.Get("X-Api-Key"))
				assert.Empty(t, r.Header.Get("Authorization"))
				assert.Equal(t, "fixture-trace", r.Header.Get("X-Catalog-Trace"))
				status := tc.firstStatus
				if r.URL.Path == "/v1/models" {
					status = tc.secondStatus
				}
				w.WriteHeader(status)
				if status == http.StatusOK {
					_, _ = io.WriteString(w, modelList)
				} else {
					_, _ = io.WriteString(w, errorPayload)
				}
			}))
			t.Cleanup(provider.Close)
			cfg := setupTestConfigManager(t, []config.UpstreamConfig{{
				Name: "fixture-channel", BaseURL: provider.URL + "/claude", ServiceType: "openai",
				APIKeys: []string{"fixture-stored-token"},
			}})
			router := newModelsRouter(cfg)
			allowInsecure := false
			response := postModels(t, router, "0", GetModelsRequest{
				Key: "fixture-entry-token", AuthHeader: "x-api-key", ServiceType: "claude",
				InsecureSkipVerify: &allowInsecure, ProxyPreferDirect: &allowInsecure,
				CustomHeaders: map[string]string{"X-Catalog-Trace": "fixture-trace"},
			})
			require.Equal(t, tc.wantStatus, response.Code, response.Body.String())
			if tc.wantStatus == http.StatusOK {
				assertModelsBodyWithStatusCode(t, response, modelList)
			} else {
				assert.JSONEq(t, errorPayload, response.Body.String())
			}
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, tc.wantPaths, paths)
			assert.Equal(t, "openai", cfg.GetConfig().Upstream[0].ServiceType)
		})
	}
}

func TestChannelCatalogReturnsGatewayErrorWithoutACompleteProviderResponse(t *testing.T) {
	for _, tc := range []struct {
		name      string
		interrupt bool
	}{
		{name: "response headers unavailable", interrupt: true},
		{name: "response body truncated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.interrupt {
					panic(http.ErrAbortHandler)
				}
				w.Header().Set("Content-Length", "20")
				_, _ = io.WriteString(w, "{}")
			}))
			t.Cleanup(provider.Close)
			cfg := setupTestConfigManager(t, []config.UpstreamConfig{{
				Name: "fixture-channel", BaseURL: provider.URL, APIKeys: []string{"fixture-key"},
			}})
			got := postModels(t, newModelsRouter(cfg), "0", GetModelsRequest{Key: "fixture-key"})
			require.Equal(t, http.StatusBadGateway, got.Code)
			assert.JSONEq(t, `{"error":"Failed to fetch models from all candidate URLs"}`, got.Body.String())
		})
	}
}

func TestChannelCatalogReportsLocalEgressFailureSeparately(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("invalid local egress configuration reached the provider")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(provider.Close)
	cfg := setupTestConfigManager(t, []config.UpstreamConfig{{
		Name: "fixture-channel", BaseURL: provider.URL, APIKeys: []string{"fixture-key"},
	}})
	got := postModels(t, newModelsRouter(cfg), "0", GetModelsRequest{
		Key: "fixture-key",
		OutboundNetwork: config.OutboundNetworkPatch{
			Set: true, Value: &config.OutboundNetworkConfig{ProxyMode: "proxy"},
		},
	})
	require.Equal(t, http.StatusServiceUnavailable, got.Code, got.Body.String())
	assert.Contains(t, got.Body.String(), "network_egress_unavailable")
}

func TestChannelCatalogUsesPlanInventoryWithoutAControlPlaneCredential(t *testing.T) {
	cfg := setupTestConfigManager(t, []config.UpstreamConfig{{
		Name: "fixture-plan", BaseURL: "https://ark.cn-beijing.volces.com/api/plan/v3", APIKeys: []string{"fixture-key"},
	}})
	got := postModels(t, newModelsRouter(cfg), "0", GetModelsRequest{Key: "fixture-key"})
	require.Equal(t, http.StatusOK, got.Code, got.Body.String())
	var response struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		StatusCode int `json:"statusCode"`
	}
	require.NoError(t, json.Unmarshal(got.Body.Bytes(), &response))
	assert.Equal(t, http.StatusOK, response.StatusCode)
	ids := make([]string, 0, len(response.Data))
	for _, model := range response.Data {
		ids = append(ids, model.ID)
	}
	assert.Equal(t, config.VolcengineAgentPlanModelIDs(), ids)
}
