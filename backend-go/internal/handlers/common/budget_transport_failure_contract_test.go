package common

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/entrybudget"
	"github.com/soulteary/yunqi/internal/httpclient"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBudgetedTransportFailureSettlesBasedOnConnection(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		withoutPrice, invalidEgress bool
		connected                   bool
	}{
		{name: "pricing rejection", withoutPrice: true},
		{name: "egress rejected before connection", invalidEgress: true},
		{name: "provider disconnect after connection", connected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var contacts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				contacts.Add(1)
				panic(http.ErrAbortHandler)
			}))
			t.Cleanup(server.Close)
			manager := entrybudget.NewManager(filepath.Join(t.TempDir(), "budget.db"))
			t.Cleanup(func() { _ = manager.Close() })
			policy := entrybudget.Policy{PrincipalID: "fixture", Period: "lifetime", LimitNanoUSD: 1_000_000, RequestCapNanoUSD: 1_000_000}
			session, err := manager.Start(context.Background(), policy, "fixture-request")
			require.NoError(t, err)
			price := 1.0
			channel := &config.UpstreamConfig{BaseURL: server.URL, ServiceType: "openai"}
			if !tc.withoutPrice {
				channel.ModelCapabilities = map[string]config.UpstreamModelCapability{
					"fixture-model": {Pricing: &config.ModelPricing{InputCacheMissPrice: &price, OutputPrice: &price}},
				}
			}
			if tc.invalidEgress {
				channel.OutboundNetwork = &config.OutboundNetworkConfig{ProxyMode: "proxy"}
			}
			const body = `{"model":"fixture-model","max_tokens":20,"messages":[{"role":"user","content":"fixture prompt"}]}`
			req, err := http.NewRequestWithContext(entrybudget.WithSession(context.Background(), session), http.MethodPost,
				server.URL+"/v1/chat/completions", strings.NewReader(body))
			require.NoError(t, err)
			resp, err := SendRequest(req, channel, &config.EnvConfig{}, false, "Chat")
			session.ParentDone()
			require.Error(t, err)
			assert.Nil(t, resp)
			if tc.withoutPrice {
				assert.ErrorIs(t, err, entrybudget.ErrPricing)
			}
			if tc.invalidEgress {
				assert.True(t, httpclient.IsEgressError(err))
			}
			store, err := manager.Store()
			require.NoError(t, err)
			ledger, err := store.Snapshot(context.Background(), policy, time.Now())
			require.NoError(t, err)
			assert.Zero(t, ledger.Reserved)
			if tc.connected {
				assert.EqualValues(t, 1, contacts.Load())
				assert.Positive(t, ledger.Spent)
			} else {
				assert.Zero(t, contacts.Load())
				assert.Zero(t, ledger.Spent)
			}
		})
	}
}
