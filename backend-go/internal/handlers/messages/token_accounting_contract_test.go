package messages

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/providers"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
)

func TestMessagesCountTokensValidatesAndCountsLocalInput(t *testing.T) {
	const path = "/v1/messages/count_tokens"
	const key = "fixture-client-key"
	manager := setupMessagesTestConfigManager(t, nil)
	env := &config.EnvConfig{ProxyAccessKey: key, MaxRequestBodySize: 1024, EnableResponseLogs: true}
	router := httpbridge.NewApp()
	router.Post(path, CountTokensHandler(env, manager, nil))
	serve := httpbridge.Handler(router)
	post := func(body, credential string, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if credential != "" {
			r.Header.Set("X-Api-Key", credential)
		}
		serve.ServeHTTP(w, r)
		require.Equal(t, status, w.Code, w.Body.String())
		return w
	}
	post(`{"messages":[]}`, "", http.StatusUnauthorized)
	post(strings.Repeat("x", 1025), key, http.StatusRequestEntityTooLarge)
	bad := post(`{"messages":`, key, http.StatusBadRequest)
	require.JSONEq(t, `{"error":"Invalid JSON"}`, bad.Body.String())

	count := func(body string) int {
		t.Helper()
		w := post(body, key, http.StatusOK)
		var result struct {
			InputTokens int `json:"input_tokens"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
		return result.InputTokens
	}
	basic := count(`{"model":"fixture-model","messages":[{"role":"user","content":"hello"}]}`)
	withTools := count(`{"model":"fixture-model","system":"Summarize the submitted inventory in one paragraph.","messages":[{"role":"user","content":"hello"}],"tools":[{"name":"lookup","input_schema":{"type":"object","properties":{"item":{"type":"string"}}}}]}`)
	require.Positive(t, basic)
	require.Greater(t, withTools, basic)
}

func TestMessagesNormalResponseEstimatesMissingUsageAndPreservesCacheInput(t *testing.T) {
	const client = `{"model":"fixture-claude","messages":[{"role":"user","content":"Summarize the recent update in two sentences."}]}`
	const answer = `"id":"msg_fixture","type":"message","role":"assistant","model":"fixture-claude","content":[{"type":"text","text":"The update is ready for review today."}],"stop_reason":"end_turn"`
	for _, tc := range []struct {
		name, usage string
		cached      int
	}{
		{name: "missing usage"},
		{name: "placeholder usage", usage: `,"usage":{"input_tokens":1,"output_tokens":1}`},
		{name: "cache-backed usage", usage: `,"usage":{"input_tokens":0,"output_tokens":1,"cache_read_input_tokens":10}`, cached: 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(w)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(client)))
			body := "{" + answer + tc.usage + "}"
			response := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
			usage, err := handleNormalResponse(c, response, &providers.ClaudeProvider{}, &config.EnvConfig{EnableResponseLogs: true}, time.Now(), []byte(client), &config.UpstreamConfig{ServiceType: "claude"}, "fixture-provider")
			require.NoError(t, err)
			require.NotNil(t, usage)
			require.Greater(t, usage.OutputTokens, 1)
			if tc.cached == 0 {
				require.Greater(t, usage.InputTokens, 1)
			} else {
				require.Zero(t, usage.InputTokens)
			}
			require.Equal(t, tc.cached, usage.CacheReadInputTokens)
			var wire types.ClaudeResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &wire))
			require.Equal(t, usage.InputTokens, wire.Usage.InputTokens)
			require.Equal(t, usage.OutputTokens, wire.Usage.OutputTokens)
			require.Equal(t, usage.CacheReadInputTokens, wire.Usage.CacheReadInputTokens)
		})
	}
}

func TestMessagesNormalResponseLeavesCommitToFailoverForInvalidBody(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{name: "non-JSON response", body: "an upstream error page", want: common.ErrInvalidResponseBody},
		{name: "empty response", body: `{"id":"msg_empty","type":"message","content":[],"stop_reason":"end_turn"}`, want: common.ErrEmptyNonStreamResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(w)
			response := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(tc.body))}
			usage, err := handleNormalResponse(c, response, &providers.ClaudeProvider{}, &config.EnvConfig{}, time.Now(), nil, &config.UpstreamConfig{ServiceType: "claude"}, "fixture-provider")
			require.ErrorIs(t, err, tc.want)
			require.Nil(t, usage)
			require.False(t, httpbridge.Writer(c).Written())
			require.Empty(t, w.Body.String())
		})
	}
}
