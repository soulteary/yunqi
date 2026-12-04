package vectors

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestVectorsModelCatalogUsesConfiguredRouteAndUpstreamStatus(t *testing.T) {
	const key = "fixture-catalog-key"
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer fixture-catalog-key" && r.Header.Get("X-Api-Key") != key {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"catalog credential rejected"}`)
			return
		}
		if r.Header.Get("X-Fixture-Scenario") == "override" && r.Header.Get("X-Api-Key") != key {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.Header.Get("X-Fixture-Scenario") {
		case "unavailable":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"catalog unavailable"}`)
		case "truncated":
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, `{"models":`)
		default:
			_, _ = io.WriteString(w, `{"data":[{"id":"fixture-model"}]}`)
		}
	}))
	t.Cleanup(upstream.Close)
	manager := newVectorsTestConfigManager(t)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	require.NoError(t, manager.AddVectorsUpstream(config.UpstreamConfig{
		Name: "fixture-catalog", BaseURL: upstream.URL, APIKeys: []string{key}, ServiceType: "openai",
	}))
	app := httpbridge.NewApp()
	const path = "/api/vectors/channels"
	app.Post(path+"/:id/models", GetChannelModels(manager))
	handler := httpbridge.Handler(app)
	request := func(id, arguments string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path+id+"/models", strings.NewReader(arguments))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		require.Equal(t, want, w.Code, "%s: %s", id, w.Body.String())
		return w
	}

	request("/unknown", `{}`, http.StatusBadRequest)
	request("/0", `{`, http.StatusBadRequest)
	request("/9", `{"key":"fixture-catalog-key"}`, http.StatusNotFound)
	request("/0", `{}`, http.StatusBadRequest)
	require.Zero(t, calls.Load())

	response := request("/0", `{"key":"fixture-catalog-key"}`, http.StatusOK)
	require.JSONEq(t, `{"data":[{"id":"fixture-model"}],"statusCode":200}`, response.Body.String())
	response = request("/0", `{"key":"fixture-catalog-key","authHeader":"X-Api-Key","customHeaders":{"X-Fixture-Scenario":"override"}}`, http.StatusOK)
	require.JSONEq(t, `{"data":[{"id":"fixture-model"}],"statusCode":200}`, response.Body.String())
	response = request("/0", `{"key":"fixture-invalid-key"}`, http.StatusBadRequest)
	var details struct {
		StatusCode int    `json:"statusCode"`
		Details    string `json:"details"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &details))
	require.Equal(t, http.StatusUnauthorized, details.StatusCode)
	require.JSONEq(t, `{"error":"catalog credential rejected"}`, details.Details)
	response = request("/0", `{"key":"fixture-catalog-key","customHeaders":{"X-Fixture-Scenario":"unavailable"}}`, http.StatusServiceUnavailable)
	require.JSONEq(t, `{"error":"catalog unavailable"}`, response.Body.String())
	request("/0", `{"key":"fixture-catalog-key","customHeaders":{"X-Fixture-Scenario":"truncated"}}`, http.StatusInternalServerError)

}
