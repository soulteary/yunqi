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

func TestStreamPreflightInspectionCountsBlankMalformedAndUsageData(t *testing.T) {
	event := strings.Join([]string{
		": heartbeat", "event:", "data:", "data: {bad",
		"event: content_block_start", `data: {"type":"content_block_start","content_block":{"type":"text"}}`,
		"event: content_block_start", `data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}`,
		"event: message_delta", `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}}`,
		`data: {"type":"message_start","message":{"usage":{"input_tokens":7}}}`,
	}, "\n")
	inspected := inspectStreamPreflightEvent(event)
	require.Equal(t, []string{"content_block_start", "message_delta"}, inspected.sseEvents)
	require.Equal(t, []string{"content_block_start", "content_block_delta", "message_delta", "message_start"}, inspected.dataTypes)
	require.Equal(t, []string{"text"}, inspected.contentBlockType)
	require.Equal(t, []string{"text_delta"}, inspected.deltaTypes)
	require.Equal(t, []string{"end_turn"}, inspected.stopReasons)
	require.Equal(t, []string{"usage.output_tokens", "message.usage.input_tokens"}, inspected.usageKeys)
	require.Equal(t, 4, inspected.jsonLines)
	require.Equal(t, 1, inspected.nonJSONDataLines)
	require.Equal(t, 1, inspected.jsonParseErrors)
}

func TestClaudeStreamSynthesisKeepsBlockOrderAndIncompleteToolInput(t *testing.T) {
	data := strings.Join([]string{
		`data: {"type":"message_start","message":{"model":"fixture-model","usage":{"input_tokens":5}}}`,
		`data: {"type":"content_block_delta","index":9,"delta":{"type":"text_delta","text":"orphan"}}`,
		`data: {"type":"content_block_start","index":4,"content_block":{"type":"tool_use","id":"fixture-call","name":"lookup"}}`,
		`data: {"type":"content_block_start","index":2,"content_block":{"type":"text","text":"initial "}}`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"opaque fixture"}}`,
		`data: {"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"text"}}`,
		`data: {"type":"content_block_delta","index":4,"delta":{"type":"input_json_delta","partial_json":"{\"unfinished\":"}}`,
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":"END"},"usage":{"output_tokens":3}}`,
		`data: {"type":"message_stop"}`,
	}, "\n")
	body, err := synthesizeClaudeMessageFromSSE([]byte(data))
	require.NoError(t, err)
	root := gjson.ParseBytes(body)
	require.True(t, strings.HasPrefix(root.Get("id").String(), "msg_bridge_"))
	require.Equal(t, "fixture-model", root.Get("model").String())
	require.Equal(t, "end_turn", root.Get("stop_reason").String())
	require.Equal(t, "END", root.Get("stop_sequence").String())
	require.JSONEq(t, `{"input_tokens":5,"output_tokens":3}`, root.Get("usage").Raw)
	require.JSONEq(t, `[{"type":"redacted_thinking","data":"opaque fixture"},{"type":"text","text":"initial text"},{"type":"tool_use","id":"fixture-call","name":"lookup","input":{}}]`, root.Get("content").Raw)
}

func TestTerminalGuardReportsAnIncompleteDownstreamFrameOnce(t *testing.T) {
	raw := terminalGuardPrefixes["responses"] + terminalGuardEnds["responses"]
	response := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(raw))}
	recorder := httptest.NewRecorder()
	ctx, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(ctx, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
	_, err := withStreamTerminalGuard(ctx, response, "responses", "responses", func() (*types.Usage, error) {
		_, readErr := io.ReadAll(response.Body)
		require.NoError(t, readErr)
		w := httpbridge.Writer(ctx)
		_, writeErr := w.Write([]byte(terminalGuardPrefixes["responses"] + `data: {"type":"response.comp`))
		return nil, writeErr
	})
	require.ErrorIs(t, err, ErrStreamUnexpectedEOF)
	body := recorder.Body.String()
	require.Contains(t, body, "hello")
	require.Equal(t, 1, strings.Count(body, "event: response.incomplete"))
	require.NotContains(t, body, `"type":"response.comp`)
}
