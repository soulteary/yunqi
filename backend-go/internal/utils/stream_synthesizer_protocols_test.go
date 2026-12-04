package utils

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGeminiStreamSynthesizerCollectsTextAndFunctionArguments(t *testing.T) {
	synthesizer := NewStreamSynthesizer("gemini")
	for _, frame := range []string{
		`{"candidates":[]}`,
		`{"candidates":[null]}`,
		`{"candidates":[{"finishReason":"STOP"}]}`,
		`{"candidates":[{"content":{"parts":[null,{"text":"Checking "}]}}]}`,
		`{"candidates":[{"content":{"parts":[{"text":"weather"},{"functionCall":{"name":"lookup_weather","args":{"city":"Paris","days":2}}}]}}]}`,
	} {
		synthesizer.ProcessLine("data: " + frame)
	}
	require.Equal(t, "Checking weather\nTool Call: lookup_weather({\"city\":\"Paris\",\"days\":2})", synthesizer.GetSynthesizedContent())
	require.False(t, synthesizer.IsParseFailed())
}

func TestOpenAIStreamSynthesizerRecoversAndOrdersToolCalls(t *testing.T) {
	synthesizer := NewStreamSynthesizer("openai")
	synthesizer.ProcessLine("data: {malformed")
	require.True(t, synthesizer.IsParseFailed())
	synthesizer.ProcessLine("data: {another malformed frame")
	require.Equal(t, 1, strings.Count(synthesizer.GetSynthesizedContent(), "解析警告"))
	for _, event := range []string{
		`data: {"choices":[]}`,
		`data: {"choices":[null]}`,
		`data: {"choices":[{"finish_reason":"tool_calls"}]}`,
		`data: {"choices":[{"delta":{"content":"Starting","tool_calls":[null,{"index":2,"id":"call_2","function":{"name":"lookup","arguments":"{\"city\":"}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"id":"call_0","function":{"name":"list"}},{"index":2,"function":{"arguments":"\"Paris\"}"}}]}}]}`,
		`data: [DONE]`,
	} {
		synthesizer.ProcessLine(event)
	}
	require.False(t, synthesizer.IsParseFailed())
	require.True(t, synthesizer.HasToolCalls())
	require.True(t, strings.HasSuffix(synthesizer.GetSynthesizedContent(),
		"Starting\nTool Call: list({}) [ID: call_0]\nTool Call: lookup({\"city\":\"Paris\"}) [ID: call_2]"))
}

func TestClaudeStreamSynthesizerMergesOnlyMatchingAdjacentToolBlocks(t *testing.T) {
	synthesizer := NewStreamSynthesizer("claude")
	for _, event := range []string{
		`{"type":"message_start","message":{"content":[null,{"type":"text","text":"Start "}]}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"text"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":" continued"}}`,
		`{"type":"content_block_delta","index":3,"delta":{"type":"thinking_delta","thinking":"private reasoning"}}`,
		`{"type":"content_block_start","index":4,"content_block":{"type":"tool_use","id":"call_4","name":"lookup"}}`,
		`{"type":"content_block_start","index":5,"content_block":{"type":"tool_use","id":"call_4"}}`,
		`{"type":"content_block_delta","index":5,"delta":{"type":"input_json_delta","partial_json":"{\"city\":"}}`,
		`{"type":"content_block_delta","index":5,"delta":{"type":"input_json_delta","partial_json":"\"Paris\"}"}}`,
		`{"type":"content_block_start","index":6,"content_block":{"type":"tool_use","id":"call_6","name":"list"}}`,
		`{"type":"content_block_start","index":7,"content_block":{"type":"tool_use","id":"different_id"}}`,
		`{"type":"content_block_delta","index":7,"delta":{"type":"input_json_delta","partial_json":"{\"item\":1}"}}`,
		`{"type":"message_delta","delta":{"text":" done"}}`,
	} {
		synthesizer.ProcessLine("data: " + event)
	}
	want := "Start text continued done\nTool Call: lookup({\"city\":\"Paris\"}) [ID: call_4]\n" +
		"Tool Call: list({}) [ID: call_6]\nTool Call: unknown_tool({\"item\":1}) [ID: different_id]"
	require.True(t, synthesizer.HasToolCalls())
	require.Equal(t, want, synthesizer.GetSynthesizedContent())
	require.Equal(t, want, synthesizer.GetSynthesizedContent())
}
