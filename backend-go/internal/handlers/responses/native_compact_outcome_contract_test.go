package responses

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/entrybudget"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNativeCompactRetriesThroughLocalSummaryAfterTransportFailure(t *testing.T) {
	const summary = `{"id":"resp_summary","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"The fixture has a local summary."}]}],"usage":{"input_tokens":20,"output_tokens":9,"total_tokens":29}}`
	var mu sync.Mutex
	var paths []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		assert.Equal(t, "Bearer fixture-provider-key", r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/v1/responses/compact":
			panic(http.ErrAbortHandler)
		case "/v1/responses":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, summary)
		default:
			t.Error("unexpected provider path")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)
	router, _ := newCompactTestRouter(t, []config.UpstreamConfig{{
		Name: "fixture-native", BaseURL: upstream.URL, Status: "active", ServiceType: "responses", APIKeys: []string{"fixture-provider-key"},
	}})
	got := performCompactRequest(t, router, `{"model":"fixture-model","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Summarize this fixture."}]}]}`)
	require.Equal(t, http.StatusOK, got.Code, got.Body.String())
	assert.Contains(t, got.Body.String(), "The fixture has a local summary.")
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"/v1/responses/compact", "/v1/responses"}, paths)
}

func TestNativeCompactReturnsPricingRejectionBeforeTransport(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("an unpriced request must not contact the provider")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(provider.Close)
	manager := entrybudget.NewManager(filepath.Join(t.TempDir(), "budget.db"))
	t.Cleanup(func() { _ = manager.Close() })
	budget, err := manager.Start(context.Background(), entrybudget.Policy{
		PrincipalID: "fixture-principal", Period: "lifetime", LimitNanoUSD: 1_000_000, RequestCapNanoUSD: 1_000_000,
	}, "fixture-request")
	require.NoError(t, err)
	t.Cleanup(budget.ParentDone)
	const input = `{"model":"fixture-model","input":"fixture prompt","max_output_tokens":20}`
	inbound := httptest.NewRequestWithContext(entrybudget.WithSession(context.Background(), budget), http.MethodPost,
		"/v1/responses/compact", strings.NewReader(input))
	recorder := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(c, inbound)
	ok, failure := tryCompactWithKey(c, &config.UpstreamConfig{BaseURL: provider.URL, ServiceType: "responses"},
		"fixture-provider-key", []byte(input), &config.EnvConfig{}, nil, nil)
	require.False(t, ok)
	require.NotNil(t, failure)
	assert.ErrorIs(t, failure.err, entrybudget.ErrPricing)
	assert.False(t, failure.shouldFailover)
	assert.Contains(t, string(failure.body), "Request could not reserve its entry budget")
	assert.False(t, httpbridge.Writer(c).Written())
}
