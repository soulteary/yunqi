package responses

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponsesCompactionTriggerUsesLocalProviderConversion(t *testing.T) {
	const input = `{"model":"fixture-model","store":false,"input":[{"type":"message","role":"user","content":"fixture to summarize"},{"type":"compaction_trigger"}]}`
	const summary = `{"id":"chatcmpl_fixture","model":"fixture-model","choices":[{"message":{"role":"assistant","content":"Compact fixture summary."},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":4,"total_tokens":16}}`
	for _, tc := range []struct {
		name         string
		multi        bool
		primaryReply int
		want         int
		backupHits   int32
	}{
		{name: "single local compaction success", primaryReply: 200, want: 200},
		{name: "single local compaction exhausted", primaryReply: 502, want: 503},
		{name: "multi local compaction fallback", multi: true, primaryReply: 502, want: 200, backupHits: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newProvider := func(status int, hits *atomic.Int32) string {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hits.Add(1)
					assert.Equal(t, "/v1/chat/completions", r.URL.Path)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(status)
					if status == http.StatusOK {
						_, _ = io.WriteString(w, summary)
					} else {
						_, _ = io.WriteString(w, `{"error":{"message":"fixture compact provider error","type":"invalid_request_error"}}`)
					}
				}))
				t.Cleanup(server.Close)
				return server.URL
			}
			var primaryHits, backupHits atomic.Int32
			channels := []config.UpstreamConfig{{
				Name: "fixture-primary", ChannelUID: "fixture-primary", ServiceType: "openai", Status: "active", Priority: 1,
				BaseURL: newProvider(tc.primaryReply, &primaryHits), APIKeys: []string{"fixture-primary-key"}, AllowUnknownContext: true,
			}}
			if tc.multi {
				channels = append(channels, config.UpstreamConfig{
					Name: "fixture-backup", ChannelUID: "fixture-backup", ServiceType: "openai", Status: "active", Priority: 2,
					BaseURL: newProvider(http.StatusOK, &backupHits), APIKeys: []string{"fixture-backup-key"}, AllowUnknownContext: true,
				})
			}
			app := newResponsesTestRouterWithUpstreams(t, channels, nil, nil)
			got := performResponsesHandlerRequest(t, app, input)
			require.Equal(t, tc.want, got.Code, got.Body.String())
			assert.EqualValues(t, 1, primaryHits.Load())
			assert.Equal(t, tc.backupHits, backupHits.Load())
			if tc.want == http.StatusOK {
				var response types.ResponsesResponse
				require.NoError(t, json.Unmarshal(got.Body.Bytes(), &response))
				assertLocalCompactionItem(t, response, "Compact fixture summary.")
			}
		})
	}
}
