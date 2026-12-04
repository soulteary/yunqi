package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGeminiCompatibilityDiagnosisCachesAndRefreshesEvidence(t *testing.T) {
	const credential = "fixture-gemini-key"
	var calls atomic.Int64
	var leak atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/v1beta/models/gemini-3.5-flash:streamGenerateContent", r.URL.Path)
		assert.Equal(t, "sse", r.URL.Query().Get("alt"))
		assert.Equal(t, credential, r.Header.Get("X-Goog-Api-Key"))
		assert.Equal(t, "probe", r.Header.Get("X-Test-Purpose"))
		w.Header().Set("Content-Type", "text/event-stream")
		if leak.Load() {
			_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"text":"<think>shown</think>"}]}}]}`+"\n\n")
			return
		}
		_, _ = fmt.Fprint(w, `data: {"candidates":[null,{"content":{"parts":[null,{"text":"ready","thought_signature":"fixture-signature"}]}}]}`+"\n\n")
	}))
	t.Cleanup(upstream.Close)
	cacheKey := fmt.Sprintf("compat:gemini:%s:%s:gemini", upstream.URL, credential)
	t.Cleanup(func() {
		compatDiagnoseCache.Lock()
		delete(compatDiagnoseCache.entries, cacheKey)
		compatDiagnoseCache.Unlock()
	})

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	configuration, err := json.Marshal(config.Config{GeminiUpstream: []config.UpstreamConfig{
		{Name: "configured", BaseURL: upstream.URL, ServiceType: "gemini", APIKeys: []string{credential},
			CustomHeaders: map[string]string{"X-Test-Purpose": "probe"}},
		{Name: "no credentials", BaseURL: upstream.URL, ServiceType: "gemini"},
	}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(cfgPath, configuration, 0o600))
	manager, err := config.NewConfigManager(cfgPath, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })

	router := httpbridge.NewApp()
	router.Post("/gemini/:id/compat", DiagnoseChannelCompat(manager, "gemini"))
	serve := httpbridge.Handler(router)
	request := func(id string, expectedStatus int) []byte {
		t.Helper()
		response := httptest.NewRecorder()
		serve.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/gemini/"+id+"/compat", nil))
		require.Equal(t, expectedStatus, response.Code, response.Body.String())
		return response.Body.Bytes()
	}
	require.JSONEq(t, `{"error":"invalid channel id"}`, string(request("invalid", http.StatusBadRequest)))
	require.NotEmpty(t, request("42", http.StatusNotFound))
	require.JSONEq(t, `{"error":"no_api_key"}`, string(request("1", http.StatusBadRequest)))
	require.Zero(t, calls.Load())

	var first CompatDiagnoseResult
	require.NoError(t, json.Unmarshal(request("0", http.StatusOK), &first))
	require.False(t, first.Cached)
	require.Equal(t, map[string]bool{"stripThoughtSignature": false}, first.Recommendations)
	require.Equal(t, "thought_signature properly contained", first.Evidence["stripThoughtSignature"])
	require.Nil(t, first.URLRecommendations)
	require.Equal(t, int64(2), calls.Load())

	var cached CompatDiagnoseResult
	require.NoError(t, json.Unmarshal(request("0", http.StatusOK), &cached))
	require.True(t, cached.Cached)
	require.Equal(t, first.Recommendations, cached.Recommendations)
	require.Equal(t, first.Evidence, cached.Evidence)
	require.Equal(t, int64(2), calls.Load())

	compatDiagnoseCache.Lock()
	entry := compatDiagnoseCache.entries[cacheKey]
	if entry != nil {
		entry.expiresAt = time.Now().Add(-time.Minute)
	}
	compatDiagnoseCache.Unlock()
	require.NotNil(t, entry)
	leak.Store(true)
	var refreshed CompatDiagnoseResult
	require.NoError(t, json.Unmarshal(request("0", http.StatusOK), &refreshed))
	require.False(t, refreshed.Cached)
	require.Equal(t, map[string]bool{"stripThoughtSignature": true}, refreshed.Recommendations)
	require.Equal(t, "thought_signature leaked into visible text", refreshed.Evidence["stripThoughtSignature"])
	require.Equal(t, int64(4), calls.Load())
}

func TestGeminiCompatibilityProbeUsesConfiguredVersionAndAuth(t *testing.T) {
	for _, tc := range []struct {
		name     string
		baseURL  string
		wantPath string
	}{
		{"default", "https://provider.example.test", "/v1beta/models/fixture-model:streamGenerateContent"},
		{"configured v1", "https://provider.example.test/prefix/v1/", "/prefix/v1/models/fixture-model:streamGenerateContent"},
		{"configured v1beta", "https://provider.example.test/prefix/v1beta", "/prefix/v1beta/models/fixture-model:streamGenerateContent"},
		{"disabled prefix", "https://provider.example.test/prefix#", "/prefix/models/fixture-model:streamGenerateContent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := &config.UpstreamConfig{ServiceType: "gemini", AuthHeader: "x-api-key"}
			request, err := buildGeminiCompatRequest(tc.baseURL, "fixture-model", []byte(`{}`), channel, "fixture-credential")
			require.NoError(t, err)
			require.Equal(t, tc.wantPath, request.URL.Path)
			require.Equal(t, "sse", request.URL.Query().Get("alt"))
			require.Equal(t, "fixture-credential", request.Header.Get("X-Api-Key"))
			require.Empty(t, request.Header.Get("X-Goog-Api-Key"))
		})
	}
}
