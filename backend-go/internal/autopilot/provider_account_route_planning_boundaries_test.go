package autopilot

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestProviderPlanningBindsNewCredentialToVerifiedEndpoint(t *testing.T) {
	const uid, oldKey, newKey = "fixture-account", "fixture-original-key", "fixture-new-key"
	var rejected, verified atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+newKey {
			t.Errorf("verification contacted the provider with an unexpected credential")
			http.Error(w, "fixture authorization error", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/first/v1/chat/completions":
			rejected.Add(1)
			http.Error(w, "fixture route unavailable", http.StatusServiceUnavailable)
		case "/alternate/v1/chat/completions":
			verified.Add(1)
			_, _ = fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
		default:
			t.Errorf("unexpected verification URL %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(site.Close)
	original := config.ProviderCandidate{BaseURL: site.URL + "/first/v1", Region: "primary", Priority: 1}
	alternate := config.ProviderCandidate{BaseURL: site.URL + "/alternate/v1", Region: "secondary", Priority: 2}
	tmpl := &config.ProviderTemplate{ProviderID: "fixture-provider", Routes: []config.ProviderRoute{
		{ChannelKind: "messages", ServiceType: "claude", Candidates: []config.ProviderCandidate{original}},
		{ChannelKind: "chat", ServiceType: "openai", Candidates: []config.ProviderCandidate{original, alternate}, SupportedModels: []string{"fixture-model"}},
	}}
	existing := []config.AccountChannel{{Kind: "messages", Upstream: config.UpstreamConfig{
		AccountUID: uid, ChannelUID: "fixture-existing-route", Name: "fixture-provider-messages", ServiceType: "claude",
		APIKeys: []string{oldKey}, APIKeyConfigs: []config.APIKeyConfig{{Key: oldKey, BaseURL: original.BaseURL}},
	}}}
	additions, status, err := planProviderAccountRouteAdditions(t.Context(), config.Config{}, tmpl, uid, []string{oldKey, newKey}, existing)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status)
	require.EqualValues(t, 1, rejected.Load())
	require.EqualValues(t, 1, verified.Load())
	require.Len(t, additions, 1)
	addition := additions[0]
	require.Equal(t, "chat", addition.Kind)
	require.Equal(t, uid, addition.Upstream.AccountUID)
	require.Equal(t, []string{original.BaseURL, alternate.BaseURL}, addition.Upstream.BaseURLs)
	require.Equal(t, []string{"fixture-model"}, addition.Upstream.SupportedModels)
	require.Equal(t, []config.APIKeyConfig{
		{Key: oldKey, BaseURL: original.BaseURL, CredentialUID: config.GenerateCredentialUID(uid, oldKey)},
		{Key: newKey, BaseURL: alternate.BaseURL, CredentialUID: config.GenerateCredentialUID(uid, newKey)},
	}, addition.Upstream.APIKeyConfigs)
}

func TestProviderPlanningRejectsConflictingRouteAndEmptyBindings(t *testing.T) {
	tmpl := &config.ProviderTemplate{ProviderID: "fixture-provider", Routes: []config.ProviderRoute{
		{ChannelKind: "messages", ServiceType: "claude"}, {ChannelKind: "chat", ServiceType: "openai"},
	}}
	const uid = "fixture-account"
	existing := []config.AccountChannel{{Kind: "messages", Upstream: config.UpstreamConfig{
		ServiceType: "claude", Name: "fixture-provider", APIKeys: []string{"fixture-key"},
	}}}
	additions, status, err := planProviderAccountRouteAdditions(t.Context(), config.Config{}, tmpl, uid, nil, nil)
	require.Error(t, err)
	require.Equal(t, http.StatusNotFound, status)
	require.Empty(t, additions)

	duplicate := providerRouteName(existing[0].Upstream.Name, tmpl.Routes[1], true)
	occupied := config.Config{ChatUpstream: []config.UpstreamConfig{{Name: duplicate}}}
	additions, status, err = planProviderAccountRouteAdditions(t.Context(), occupied, tmpl, uid, []string{"fixture-key"}, existing)
	require.ErrorContains(t, err, duplicate)
	require.Equal(t, http.StatusConflict, status)
	require.Empty(t, additions)

	additions, status, err = planProviderAccountRouteAdditions(t.Context(), config.Config{}, tmpl, uid, []string{"fixture-key"}, existing)
	require.ErrorContains(t, err, "fixture-provider")
	require.Equal(t, http.StatusBadRequest, status)
	require.Empty(t, additions)
	keyConfigs, urls, err := bindProviderRouteKeys(tmpl, tmpl.Routes[1], []string{"   "})
	require.ErrorContains(t, err, "apiKeys")
	require.Empty(t, keyConfigs)
	require.Empty(t, urls)
}
