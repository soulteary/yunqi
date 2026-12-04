package messages

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGeminiModelDiscoveryPreservesExplicitVersionsAndAuthentication(t *testing.T) {
	for _, tc := range []struct {
		name, baseSuffix, path, header, wantAuth string
	}{
		{name: "default version", path: "/v1beta/models/fixture-model", header: "X-Goog-Api-Key", wantAuth: "fixture-key"},
		{name: "explicit version", baseSuffix: "/v1alpha/", path: "/v1alpha/models/fixture-model", header: "X-Goog-Api-Key", wantAuth: "fixture-key"},
		{name: "literal endpoint with auth override", baseSuffix: "/discovery#", path: "/discovery/models/fixture-model", header: "Authorization", wantAuth: "Bearer fixture-key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, tc.path, r.URL.Path)
				assert.Equal(t, tc.wantAuth, r.Header.Get(tc.header))
				_, _ = io.WriteString(w, `{"name":"models/fixture-model"}`)
			}))
			t.Cleanup(provider.Close)
			cfg := setupModelsConfigManager(t, config.Config{})
			upstream := &config.UpstreamConfig{BaseURL: provider.URL + tc.baseSuffix, ServiceType: "gemini", APIKeys: []string{"fixture-key"}}
			if tc.header == "Authorization" {
				upstream.AuthHeader = "bearer"
			}
			body, selected, ok := requestModelsFromSelection(context.Background(), cfg, &scheduler.SelectionResult{Upstream: upstream},
				http.MethodGet, "/fixture-model", scheduler.ChannelKindGemini)
			require.True(t, ok)
			assert.Same(t, upstream, selected)
			assert.JSONEq(t, `{"name":"models/fixture-model"}`, string(body))
		})
	}
}

func TestModelDiscoveryKeyCandidatesKeepActiveAndDisabledPoolsSeparate(t *testing.T) {
	cfg := setupModelsConfigManager(t, config.Config{})
	cfg.MarkKeyAsFailed("fixture-cooling-key", "Messages")
	disabled := []config.DisabledKeyInfo{{Key: "   "}, {Key: "fixture-disabled"}, {Key: " fixture-disabled "}}
	want := []modelsAPIKeyCandidate{{apiKey: "fixture-disabled", disabledFallback: true}}
	for i := 1; i <= modelsMaxKeysPerChannel; i++ {
		key := fmt.Sprintf("fixture-disabled-%d", i)
		disabled = append(disabled, config.DisabledKeyInfo{Key: key})
		if i < modelsMaxKeysPerChannel {
			want = append(want, modelsAPIKeyCandidate{apiKey: key, disabledFallback: true})
		}
	}
	assert.Nil(t, selectModelsAPIKeyCandidates(cfg, nil, "Messages"))
	assert.Empty(t, selectModelsAPIKeyCandidates(cfg, &config.UpstreamConfig{
		APIKeys: []string{"fixture-cooling-key"}, DisabledAPIKeys: disabled,
	}, "Messages"))
	assert.Equal(t, want, selectModelsAPIKeyCandidates(cfg, &config.UpstreamConfig{DisabledAPIKeys: disabled}, "Messages"))
}

func TestModelDiscoveryTriesNextPathAfterIncompleteResponse(t *testing.T) {
	var mu sync.Mutex
	var attempted []string
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attempted = append(attempted, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/truncated":
			w.Header().Set("Content-Length", "30")
			_, _ = io.WriteString(w, "{}")
		case "/complete":
			_, _ = io.WriteString(w, `{"data":[]}`)
		default:
			t.Error("unexpected catalog path")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(provider.Close)
	body, ok := requestModelsWithKey(context.Background(), provider.Client(),
		[]string{provider.URL + "/truncated", provider.URL + "/complete"}, &config.UpstreamConfig{ServiceType: "claude"},
		http.MethodGet, scheduler.ChannelKindMessages, "fixture", modelsAPIKeyCandidate{apiKey: "fixture-key"}, "")
	require.True(t, ok)
	assert.JSONEq(t, `{"data":[]}`, string(body))
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"/truncated", "/complete"}, attempted)
}
