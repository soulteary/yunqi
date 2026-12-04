package responses

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/providers"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFoldedResponsesPreservesBilledUsageAcrossContinuationTransport(t *testing.T) {
	const original = `{"model":"fixture-model","input":"Summarize the fixture.","stream":true,"store":false,"include":["existing.detail"]}`
	for _, tc := range []struct {
		name, reply string
		status      int
		billedInput int
		terminal    string
	}{
		{name: "complete continuation", reply: responsesFoldReasoningRound("rs_next", 32, "fixture final answer", true),
			status: 200, billedInput: 200, terminal: "response.completed"},
		{name: "continuation rejected", reply: `{"error":"fixture continuation unavailable"}`,
			status: 503, billedInput: 100, terminal: "response.incomplete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var continuationCalls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				continuationCalls.Add(1)
				assert.Equal(t, "/v1/responses", r.URL.Path)
				assert.Equal(t, "Bearer fixture-provider-key", r.Header.Get("Authorization"))
				var outgoing struct {
					Stream  bool     `json:"stream"`
					Include []string `json:"include"`
					Input   []struct {
						Type string `json:"type"`
					} `json:"input"`
				}
				if err := json.NewDecoder(r.Body).Decode(&outgoing); !assert.NoError(t, err) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				assert.True(t, outgoing.Stream)
				assert.Contains(t, outgoing.Include, responsesFoldEncryptedInclude)
				if assert.Len(t, outgoing.Input, 3) {
					assert.Equal(t, "reasoning", outgoing.Input[1].Type)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.reply)
			}))
			t.Cleanup(upstream.Close)
			first := responsesFoldReasoningRound("rs_first", responsesFoldStep-2, "uncommitted interim answer", true)
			const done = "event: response.output_item.done"
			summary := formatResponsesFoldSSE(map[string]interface{}{
				"type": "response.reasoning_summary_text.delta", "output_index": 0, "delta": "Fixture summary",
			})
			first = strings.Replace(first, done, summary+done, 1)
			req := &types.ResponsesRequest{Model: "fixture-model", Input: "Summarize the fixture.", Stream: true}
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(original)))
			usage, err := handleFoldedResponsesStreamSuccess(c, responsesFoldTestResp(first), &providers.ResponsesProvider{},
				&config.UpstreamConfig{BaseURL: upstream.URL, ServiceType: "responses"}, "fixture-provider-key",
				&config.EnvConfig{}, nil, req, []byte(original))
			require.NoError(t, err)
			require.NotNil(t, usage)
			assert.Equal(t, tc.billedInput, usage.InputTokens)
			assert.EqualValues(t, 1, continuationCalls.Load())
			body := recorder.Body.String()
			assert.Contains(t, body, "Fixture summary")
			assert.Equal(t, 1, strings.Count(body, "event: "+tc.terminal))
			assert.NotContains(t, body, "uncommitted interim answer")
			assert.NotContains(t, body, "fixture continuation unavailable")
			if tc.status == http.StatusOK {
				assert.Contains(t, body, "fixture final answer")
			} else {
				assert.Contains(t, body, `"reason":"upstream_error"`)
			}
		})
	}
}

func TestFoldedResponsesRejectsMalformedInitialInputsBeforeCommit(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		encoding    string
	}{
		{name: "bad content encoding", input: `{"stream":true}`, encoding: "gzip"},
		{name: "bad original request JSON", input: "{"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
			resp := responsesFoldTestResp("invalid gzip")
			t.Cleanup(func() { _ = resp.Body.Close() })
			resp.Header.Set("Content-Encoding", tc.encoding)
			usage, err := handleFoldedResponsesStreamSuccess(c, resp, &providers.ResponsesProvider{},
				&config.UpstreamConfig{ServiceType: "responses"}, "fixture-key", &config.EnvConfig{},
				nil, &types.ResponsesRequest{Stream: true}, []byte(tc.input))
			require.ErrorIs(t, err, common.ErrInvalidResponseBody)
			assert.Nil(t, usage)
			assert.False(t, httpbridge.Writer(c).Written())
			assert.Empty(t, recorder.Body.String())
		})
	}
}
