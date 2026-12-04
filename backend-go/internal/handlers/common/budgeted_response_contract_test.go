package common

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/entrybudget"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBudgetedUpstreamResponseSettlesFromDecodedProviderUsage(t *testing.T) {
	for _, tc := range []struct {
		name        string
		body        string
		status      int
		encoding    string
		compressed  bool
		wantSendErr bool
		wantReadErr bool
		wantCharge  int64
		reserveCost bool
	}{
		{
			name:   "gzip provider usage",
			body:   `{"usage":{"prompt_tokens":5,"completion_tokens":3}}`,
			status: http.StatusOK, encoding: "gzip", compressed: true, wantCharge: 8_000,
		},
		{
			name:   "provider rejects request",
			body:   `{"error":{"type":"rate_limit_error"}}`,
			status: http.StatusTooManyRequests,
		},
		{
			name:   "broken compressed response",
			body:   "fixture invalid gzip",
			status: http.StatusOK, encoding: "gzip", wantReadErr: true, reserveCost: true,
		},
		{
			name:   "unrecognized response encoding",
			body:   `{"choices":[{"message":{"content":"fixture response"}}]}`,
			status: http.StatusOK, encoding: "fixture-unknown", wantSendErr: true, reserveCost: true,
		},
		{
			name:   "missing authoritative usage",
			body:   `{"choices":[{"message":{"content":"fixture response"}}]}`,
			status: http.StatusOK, reserveCost: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := []byte(tc.body)
			if tc.compressed {
				payload = gzipRequestFixture(t, tc.body)
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if tc.encoding != "" {
					w.Header().Set("Content-Encoding", tc.encoding)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write(payload)
			}))
			t.Cleanup(upstream.Close)

			manager := entrybudget.NewManager(filepath.Join(t.TempDir(), "fixture.db"))
			t.Cleanup(func() { _ = manager.Close() })
			policy := entrybudget.Policy{PrincipalID: "fixture", Period: "lifetime", LimitNanoUSD: 1_000_000, RequestCapNanoUSD: 1_000_000}
			session, err := manager.Start(context.Background(), policy, "fixture-request")
			require.NoError(t, err)
			req, err := http.NewRequestWithContext(
				entrybudget.WithSession(context.Background(), session), http.MethodPost, upstream.URL+"/v1/chat/completions",
				strings.NewReader(`{"model":"fixture-model","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`),
			)
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept-Encoding", "gzip")

			price := 1.0
			channel := &config.UpstreamConfig{BaseURL: upstream.URL, ServiceType: "openai", ModelCapabilities: map[string]config.UpstreamModelCapability{
				"fixture-model": {Pricing: &config.ModelPricing{InputCacheMissPrice: &price, OutputPrice: &price}},
			}}
			resp, err := SendRequest(req, channel, &config.EnvConfig{}, false, "Chat")
			if tc.wantSendErr {
				require.Error(t, err)
				assert.Nil(t, resp)
			} else {
				require.NoError(t, err)
				require.NotNil(t, resp)
				t.Cleanup(func() { _ = resp.Body.Close() })
				assert.Equal(t, tc.status, resp.StatusCode)
				body, err := io.ReadAll(resp.Body)
				if tc.wantReadErr {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
					assert.Equal(t, tc.body, string(body))
				}
				assert.Empty(t, resp.Header.Get("Content-Encoding"))
				require.NoError(t, resp.Body.Close())
				require.NoError(t, resp.Body.Close())
			}
			session.ParentDone()
			store, err := manager.Store()
			require.NoError(t, err)
			ledger, err := store.Snapshot(context.Background(), policy, time.Now())
			require.NoError(t, err)
			assert.Zero(t, ledger.Reserved)
			if tc.reserveCost {
				assert.Positive(t, ledger.Spent)
			} else {
				assert.InDelta(t, tc.wantCharge, ledger.Spent, 1)
			}
		})
	}
}
