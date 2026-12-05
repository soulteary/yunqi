package utils

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
)

func TestWireDiagnosticsSynthesizesExtensionEventsAroundStandardResponsesItems(t *testing.T) {
	synthesis := NewStreamSynthesizer("responses")
	for _, line := range []string{
		"", "event: message", "data:",
		`data: {"type":"provider.heartbeat","delta":"ignored heartbeat"}`,
		`data: {"type":"response.provider_extensions.added","output_index":3,"item":{"type":"vendor_summary","content":["provider note",null,{"text":"provider details"}]}}`,
		`data: {"type":"response.vendor_reasoning.delta","output_index":1,"delta":"reasoning fragment","call_id":"fixture-linked-call"}`,
		`data: {"type":"response.output_item.added","output_index":4,"item":{"type":"function_call","id":"fixture-tool","name":"lookup","namespace":"storage","arguments":{"key":"fixture"}}}`,
		`data: {"type":"response.completed","response":{"output":[null,{"type":"message","content":"final answer"}]}}`,
		"data: [DONE]",
	} {
		synthesis.ProcessLine(line)
	}
	require.False(t, synthesis.IsParseFailed())
	require.True(t, synthesis.HasToolCalls())
	content := synthesis.GetSynthesizedContent()
	require.Contains(t, content, "final answer\nprovider note\nprovider details")
	require.Contains(t, content, "Reasoning:\nreasoning fragment")
	require.Contains(t, content, "response.vendor_reasoning.delta [call_id: fixture-linked-call]")
	require.Contains(t, content, `Tool Call: storage.lookup({"key":"fixture"}) [ID: fixture-tool]`)
	require.NotContains(t, content, "ignored heartbeat")
}

func TestWireDiagnosticsClaudeSynthesizesLateToolDeltaAndContinuesAfterMissingBlocks(t *testing.T) {
	synthesis := NewStreamSynthesizer("claude")
	for _, line := range []string{
		`data: {"type":"content_block_start","index":1}`,
		`data: {"type":"content_block_delta","index":1}`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"id\":7}"}}`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"fixture-late","name":"lookup"}}`,
		`data: {"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"results ready"}}`,
	} {
		synthesis.ProcessLine(line)
	}
	require.False(t, synthesis.IsParseFailed())
	require.Contains(t, synthesis.GetSynthesizedContent(), "results ready")
	require.Contains(t, synthesis.GetSynthesizedContent(), `Tool Call: lookup({"id":7}) [ID: fixture-late]`)
}

func TestWireDiagnosticsTokenEstimationUsesTextFallbackForIncompleteRequests(t *testing.T) {
	for name, estimate := range map[string]func([]byte) int{
		"messages": EstimateRequestTokens, "responses": EstimateResponsesRequestTokens, "gemini": EstimateGeminiRequestTokens,
	} {
		t.Run(name, func(t *testing.T) {
			const partial = `{"fixture":"partially written`
			require.Zero(t, estimate(nil))
			require.Equal(t, EstimateTokens(partial), estimate([]byte(partial)))
		})
	}
	require.Equal(t, EstimateTokens("100"), EstimateResponsesRequestTokens([]byte(`{"input":100}`)))
	require.Zero(t, EstimateMessagesTokens(nil))
	require.Zero(t, EstimateMessagesTokens(func() {}))
	require.Equal(t, EstimateTokens(`"legacy text"`), EstimateMessagesTokens("legacy text"))
}

func TestWireDiagnosticsTokenEstimationKeepsTypedLegacyToolFields(t *testing.T) {
	input := &types.ToolUse{ID: "fixture-call", Name: "lookup", Input: "records"}
	require.Equal(t, EstimateTokens(`{"id":"fixture-call","name":"lookup","input":"records"}`), EstimateResponsesOutputTokens(
		[]types.ResponsesItem{{Type: "function_call", ToolUse: input}},
	))
	require.Equal(t, EstimateTokens("search notes"), EstimateResponsesOutputTokens(
		[]types.ResponsesItem{{Type: "function_call", Content: "search notes"}},
	))
	require.Equal(t, EstimateTokens(`{"count":2}`), EstimateResponsesOutputTokens(
		[]types.ResponsesItem{{Type: "message", Content: map[string]any{"count": 2}}},
	))
}

func TestWireDiagnosticsFormatsMixedInputWithoutDroppingData(t *testing.T) {
	const body = `{"message":{"role":"assistant","content":[{"type":"text","text":"fixture"},"unclassified"]},"input":[{"role":"user","content":"request"},{"type":"vendor_fixture","flag":true},{"note":"handwritten"},false],"toolResult":{"type":"function_call_output","output":"complete"}}`
	summary := FormatJSONBytesForLog([]byte(body), 0)
	require.JSONEq(t, body, summary)
	require.Contains(t, summary, `{"type": "function_call_output", "output": "complete"}`)
}

func TestWireDiagnosticsResponseDecoderKeepsMetadataOnInvalidCompressedBody(t *testing.T) {
	const content = "invalid compressed fixture"
	for _, encoding := range []string{"gzip", "deflate", "unsupported"} {
		t.Run(encoding, func(t *testing.T) {
			const length = "26"
			original := &fixtureResponseBody{Reader: strings.NewReader(content)}
			response := &http.Response{
				Header: http.Header{"Content-Encoding": {encoding}, "Content-Length": {length}}, Body: original,
			}
			require.Error(t, DecompressResponseBodyIfNeeded(response))
			require.Same(t, original, response.Body)
			require.True(t, original.closed)
			require.Equal(t, encoding, response.Header.Get("Content-Encoding"))
			require.Equal(t, length, response.Header.Get("Content-Length"))
			require.False(t, response.Uncompressed)
		})
	}

	require.NoError(t, DecompressResponseBodyIfNeeded(nil))
	require.NoError(t, DecompressResponseBodyIfNeeded(&http.Response{}))
	reader, err := NewDecompressedReaderByEncoding("gzip", nil)
	require.NoError(t, err)
	require.Nil(t, reader)
}

type fixtureResponseBody struct {
	io.Reader
	closeErr error
	closed   bool
}

func (b *fixtureResponseBody) Close() error {
	b.closed = true
	return b.closeErr
}

func TestWireDiagnosticsReaderClosesUnderlyingResponseAndReturnsCloseError(t *testing.T) {
	closeErr := errors.New("fixture failed close")
	body := &fixtureResponseBody{Reader: strings.NewReader("fixture"), closeErr: closeErr}
	reader, err := NewDecompressedReader(nil, body)
	require.NoError(t, err)
	require.Same(t, body, reader)
	require.ErrorIs(t, reader.Close(), closeErr)
	require.True(t, body.closed)
}
