package upstreamprobe

import (
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBalanceProbeRejectsUnrecognizedProviderResponses(t *testing.T) {
	for _, tc := range []struct {
		name, provider, path, payload, message string
	}{
		{"unexpected token object", "newapi_token", "/api/usage/token/", `{"data":{"object":"account","total_available":120}}`, "unexpected object"},
		{"missing sub2api mode", "sub2api", "/v1/usage", `{"balance":20}`, "unrecognized response body"},
		{"unknown sub2api mode", "sub2api", "/v1/usage", `{"mode":"trial"}`, "unexpected mode"},
		{"missing subscription limit", "newapi_billing", "/v1/dashboard/billing/subscription", `{"object":"billing_subscription"}`, "unrecognized subscription body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newBalanceTestServer(t, map[string]http.HandlerFunc{
				tc.path: requireBearerKey(func(w http.ResponseWriter, _ *http.Request) {
					writeJSON(w, http.StatusOK, tc.payload)
				}),
			})
			t.Cleanup(srv.Close)
			result := ProbeBalance(t.Context(), BalanceProbeRequest{BaseURL: srv.URL, APIKey: "sk-test-key"}, tc.provider)
			require.False(t, result.Identified)
			require.Nil(t, result.Remaining)
			require.ErrorContains(t, result.Err, tc.message)
		})
	}
}

func TestBalanceProbePreservesSubscriptionRateWindowAndUnit(t *testing.T) {
	srv := newBalanceTestServer(t, map[string]http.HandlerFunc{
		"/v1/usage": requireBearerKey(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, `{"mode":"quota_limited","quota":{"limit":100,"used":30,"remaining":70,"unit":"credits"},"rate_limits":[{"window":"week","limit":500,"used":120,"remaining":380,"reset_at":1800000000}]}`)
		}),
	})
	t.Cleanup(srv.Close)
	result := ProbeBalance(t.Context(), BalanceProbeRequest{BaseURL: srv.URL, APIKey: "sk-test-key"}, "sub2api")
	require.NoError(t, result.Err)
	require.True(t, result.Identified)
	require.Equal(t, "key", result.Scope)
	require.Equal(t, "credits", result.OriginalUnit)
	reset := int64(1800000000)
	require.Equal(t, []BalanceRateWindow{{Window: "week", Limit: 500, Used: 120, Remain: 380, ResetAt: &reset}}, result.RateWindows)
}

func TestBalanceProbeDoesNotTreatMissingBillingUsageAsZero(t *testing.T) {
	srv := newBalanceTestServer(t, map[string]http.HandlerFunc{
		"/v1/dashboard/billing/subscription": requireBearerKey(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, `{"hard_limit_usd":10}`)
		}),
		"/v1/dashboard/billing/usage": requireBearerKey(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, `{"object":"list","data":[]}`)
		}),
	})
	t.Cleanup(srv.Close)
	result := ProbeBalance(t.Context(), BalanceProbeRequest{BaseURL: srv.URL, APIKey: "sk-test-key"}, "newapi_billing")
	require.ErrorContains(t, result.Err, "unrecognized usage body")
	require.False(t, result.Identified)
	require.Nil(t, result.Used)
}

func TestBalanceAutoProbeRetainsAllEndpointFailureReasons(t *testing.T) {
	var hits atomic.Int32
	srv := newBalanceTestServer(t, map[string]http.HandlerFunc{
		"/": func(w http.ResponseWriter, req *http.Request) {
			hits.Add(1)
			switch req.URL.Path {
			case "/api/usage/token/":
				writeJSON(w, http.StatusUnauthorized, `{}`)
			case "/v1/usage":
				writeJSON(w, http.StatusBadRequest, `{}`)
			default:
				writeJSON(w, http.StatusServiceUnavailable, `{}`)
			}
		},
	})
	t.Cleanup(srv.Close)
	res := ProbeBalance(t.Context(), BalanceProbeRequest{BaseURL: srv.URL}, "auto", "unknown", "sub2api")
	require.False(t, res.Identified)
	require.Equal(t, "auto", res.Provider)
	require.Equal(t, http.StatusServiceUnavailable, res.StatusCode)
	require.EqualValues(t, 3, hits.Load())
	require.EqualError(t, res.Err, "sub2api endpoint status 400; newapi_token endpoint status 401; newapi_billing subscription status 503")
}

func TestBalanceProbeRejectsTruncatedResponses(t *testing.T) {
	for _, tc := range []struct {
		provider, brokenPath, errorStage string
	}{
		{"newapi_token", "/api/usage/token/", "request"},
		{"sub2api", "/v1/usage", "request"},
		{"newapi_billing", "/v1/dashboard/billing/subscription", "subscription request"},
		{"newapi_billing", "/v1/dashboard/billing/usage", "usage request"},
	} {
		t.Run(tc.brokenPath, func(t *testing.T) {
			srv := newBalanceTestServer(t, map[string]http.HandlerFunc{
				"/": func(w http.ResponseWriter, req *http.Request) {
					if req.URL.Path == tc.brokenPath {
						w.Header().Set("Content-Length", "128")
						writeJSON(w, http.StatusOK, `{}`)
						return
					}
					writeJSON(w, http.StatusOK, `{"hard_limit_usd":10}`)
				},
			})
			t.Cleanup(srv.Close)
			result := ProbeBalance(t.Context(), BalanceProbeRequest{BaseURL: srv.URL}, tc.provider)
			require.False(t, result.Identified)
			require.ErrorIs(t, result.Err, io.ErrUnexpectedEOF)
			require.ErrorContains(t, result.Err, tc.errorStage)
		})
	}
}

func TestBalanceProbeReportsMalformedBaseURLBeforeReadingUsage(t *testing.T) {
	result := ProbeBalance(t.Context(), BalanceProbeRequest{BaseURL: "://invalid"}, "newapi_token")
	require.False(t, result.Identified)
	require.Zero(t, result.StatusCode)
	require.ErrorContains(t, result.Err, "missing protocol scheme")
}

func TestVersionedProbeURLPreservesExplicitEndpointAndOptOut(t *testing.T) {
	for _, tc := range []struct{ base, expected string }{
		{"https://provider.example.test/custom/chat/completions", "https://provider.example.test/custom/chat/completions"},
		{"https://provider.example.test/custom#", "https://provider.example.test/custom/chat/completions"},
		{"https://provider.example.test/v2/", "https://provider.example.test/v2/chat/completions"},
	} {
		require.Equal(t, tc.expected, buildVersionedProbeURL(tc.base, "/chat/completions"))
	}
}
