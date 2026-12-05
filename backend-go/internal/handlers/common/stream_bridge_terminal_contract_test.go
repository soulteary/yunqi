package common

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestChatStreamSynthesisPreservesSparseChoiceOrderAndMetadata(t *testing.T) {
	raw := strings.Join([]string{
		": keepalive", "data:",
		`data:{"created":1780000000,"system_fingerprint":"fixture-fingerprint","choices":[{"index":3,"delta":{"role":"assistant","content":"Third "}},{"index":1,"delta":{"reasoning_content":"First thought."}}]}`,
		`data: {"id":"fixture-chat","model":"fixture-model","choices":[{"index":3,"delta":{"content":"answer"},"finish_reason":"length"},{"index":1,"delta":{"content":"First answer"},"finish_reason":"stop"}]}`,
		`data: {"choices":[],"usage":{"prompt_tokens":17,"completion_tokens":9,"total_tokens":26}}`, "data: [DONE]",
	}, "\r\n")
	body, err := synthesizeChatCompletionFromSSE([]byte(raw))
	require.NoError(t, err)
	root := gjson.ParseBytes(body)
	require.Equal(t, "fixture-chat", root.Get("id").String())
	require.EqualValues(t, 1780000000, root.Get("created").Int())
	require.Equal(t, "fixture-fingerprint", root.Get("system_fingerprint").String())
	require.JSONEq(t, `[1,3]`, root.Get("choices.#.index").Raw)
	require.Equal(t, "First thought.", root.Get("choices.0.message.reasoning_content").String())
	require.Equal(t, "Third answer", root.Get("choices.1.message.content").String())
	require.Equal(t, "length", root.Get("choices.1.finish_reason").String())
	require.EqualValues(t, 26, root.Get("usage.total_tokens").Int())
}

func TestResponsesStreamBridgeAcceptsExplicitIncompleteAndRejectsFailedTerminal(t *testing.T) {
	for _, tc := range []struct{ status, payload, message string }{
		{"incomplete", `{"type":"response.incomplete","response":{"id":"fixture-response","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`, ""},
		{"failed", `{"type":"response.failed","response":{"id":"fixture-response","status":"failed"}}`, "response.failed"},
		{"missing payload", `{"type":"response.completed","response":null}`, "response.completed/incomplete"},
		{"non-object payload", `[]`, "Responses SSE"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			result, err := readBridgeFixture(t, "data: "+tc.payload+"\n\n", "copilot")
			if tc.message != "" {
				require.ErrorContains(t, err, tc.message)
				require.Nil(t, result)
				return
			}
			require.NoError(t, err)
			require.JSONEq(t, `{"id":"fixture-response","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}`, string(result))
		})
	}
}

func TestClaudeStreamBridgeRejectsOversizedEventWithoutReturningPartialMessage(t *testing.T) {
	prefix := `data: {"type":"message_start","message":{"id":"fixture"}}` + "\n"
	result, err := readBridgeFixture(t, prefix+"data: "+strings.Repeat("x", 8*1024*1024)+"\n", "claude")
	require.ErrorContains(t, err, "token too long")
	require.Nil(t, result)
}

func readBridgeFixture(t *testing.T, body, upstream string) ([]byte, error) {
	t.Helper()
	writer := httptest.NewRecorder()
	ctx, _ := httpbridge.TestContext(writer)
	httpbridge.SetRequest(ctx, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
	resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return ReadUpstreamNonStreamBody(ctx, resp, upstream)
}

func TestTerminalGuardRejectsInvalidCompressionBeforeInvokingStreamHandler(t *testing.T) {
	recorder := httptest.NewRecorder()
	ctx, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(ctx, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Encoding": []string{"gzip"}},
		Body:       io.NopCloser(strings.NewReader("invalid gzip fixture")),
	}
	usage, err := withStreamTerminalGuard(ctx, resp, "copilot", "responses", func() (*types.Usage, error) {
		t.Fatal("handler ran after an invalid compressed body")
		return nil, nil
	})
	require.ErrorIs(t, err, ErrInvalidResponseBody)
	require.Nil(t, usage)
	require.False(t, httpbridge.Writer(ctx).Written())
}

func TestTerminalGuardClassifiesGeminiMalformedAndSentinelFinishReasons(t *testing.T) {
	for _, tc := range []struct {
		payload        string
		terminal, fail bool
	}{
		{`{"candidates":[null,{}, {"finishReason":"FINISH_REASON_UNSPECIFIED"}]}`, false, false},
		{`{"candidates":[{"finishReason":{"unknown":true}}]}`, true, true},
		{`{"candidates":[{"finishReason":"MAX_TOKENS"}]}`, true, false},
	} {
		terminal, failed := streamFrameTerminal(tc.payload, "", "gemini", true)
		require.Equal(t, tc.terminal, terminal)
		require.Equal(t, tc.fail, failed)
	}
}
