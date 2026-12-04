package converters

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
)

func TestGeminiRequestRetainsToolsAndGenerationSettings(t *testing.T) {
	var input types.GeminiRequest
	require.NoError(t, json.Unmarshal([]byte(`{
		"systemInstruction":{"parts":[{"text":"Keep answers short"}]},
		"contents":[
			{"parts":[{"text":"List products"},{"text":"Sort by name"}]},
			{"role":"model","parts":[{"text":"Look up the catalog","thought":true},{"functionCall":{"name":"catalog","id":"call-1","args":{"limit":2}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"catalog","id":"call-1","response":{"count":2}}}]}
		],
		"generationConfig":{"maxOutputTokens":50,"temperature":0.25,"topP":0.5},
		"tools":[{"functionDeclarations":[{"name":"catalog","description":"Find products","parameters":{"type":"object"}}]}]
	}`), &input))
	request, err := GeminiToResponsesRequest(&input, "target-model")
	require.NoError(t, err)
	require.Equal(t, "target-model", request["model"])
	require.Equal(t, "Keep answers short", request["instructions"])
	require.EqualValues(t, 50, request["max_output_tokens"])
	require.EqualValues(t, 0.25, request["temperature"])
	require.EqualValues(t, 0.5, request["top_p"])
	items := request["input"].([]types.ResponsesItem)
	require.Len(t, items, 4)
	require.Equal(t, "user", items[0].Role)
	blocks, ok := items[0].Content.([]types.ContentBlock)
	require.True(t, ok)
	require.Len(t, blocks, 1)
	require.Equal(t, "List products\nSort by name", blocks[0].Text)
	require.Equal(t, "reasoning", items[1].Type)
	require.Equal(t, "catalog", items[2].Name)
	require.JSONEq(t, `{"limit":2}`, items[2].Arguments)
	require.Equal(t, "function_call_output", items[3].Type)
	require.Equal(t, items[2].CallID, items[3].CallID)
	tools, err := json.Marshal(request["tools"])
	require.NoError(t, err)
	require.JSONEq(t, `[{"type":"function","name":"catalog","description":"Find products","parameters":{"type":"object"}}]`, string(tools))
}

func TestResponsesToGeminiMapsContentToolsStatusAndUsage(t *testing.T) {
	var response map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(`{
		"status":"incomplete",
		"output":[null,{"type":"message","content":[null,{"type":"output_text","text":"Found products"}]},
			{"type":"function_call","name":"catalog","arguments":"{\"limit\":2}"},
			{"type":"function_call_output","call_id":"catalog","output":{"count":2}},
			{"type":"function_call_output","output":"unknown"}],
		"usage":{"input_tokens":10,"output_tokens":3,"input_tokens_details":{"cached_tokens":2}}
	}`), &response))
	gemini, err := ResponsesResponseToGemini(response)
	require.NoError(t, err)
	require.Len(t, gemini.Candidates, 1)
	require.Equal(t, "MAX_TOKENS", gemini.Candidates[0].FinishReason)
	parts := gemini.Candidates[0].Content.Parts
	require.Len(t, parts, 3)
	require.Equal(t, "Found products", parts[0].Text)
	require.Equal(t, "catalog", parts[1].FunctionCall.Name)
	require.EqualValues(t, 2, parts[1].FunctionCall.Args["limit"])
	require.Equal(t, map[string]interface{}{"count": float64(2)}, parts[2].FunctionResponse.Response)
	require.EqualValues(t, 12, gemini.UsageMetadata.PromptTokenCount)
	require.EqualValues(t, 15, gemini.UsageMetadata.TotalTokenCount)
}

func TestResponsesToGeminiStreamEmitsDeltasAndOneCompleteToolCall(t *testing.T) {
	var state any
	var frames []types.GeminiResponse
	for _, line := range []string{
		": heartbeat",
		"event: response.output_text.delta",
		`data: {"delta":"Found"}`,
		`data: {"type":"response.reasoning_summary_text.delta","text":"Search completed"}`,
		`data: {"type":"response.output_item.added","item":{"type":"function_call","name":"catalog"}}`,
		`data: {"type":"response.function_call_arguments.delta","delta":"{\"li"}`,
		`data: {"type":"response.function_call_arguments.delta","delta":"mit\":2}"}`,
		`data: {"type":"response.function_call_arguments.done"}`,
		`data: {"type":"response.completed","response":{"status":"failed","usage":{"input_tokens":10,"output_tokens":3,"input_tokens_details":{"cached_tokens":2}}}}`,
	} {
		for _, chunk := range ConvertResponsesToGeminiStream(t.Context(), "target-model", []byte(line), &state) {
			require.True(t, strings.HasPrefix(chunk, "data: "))
			var frame types.GeminiResponse
			require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(chunk, "data: ")), &frame))
			frames = append(frames, frame)
		}
	}
	require.Len(t, frames, 3)
	require.Equal(t, "Found", frames[0].Candidates[0].Content.Parts[0].Text)
	require.True(t, frames[1].Candidates[0].Content.Parts[0].Thought)
	final := frames[2]
	require.Equal(t, "SAFETY", final.Candidates[0].FinishReason)
	require.Len(t, final.Candidates[0].Content.Parts, 1)
	call := final.Candidates[0].Content.Parts[0].FunctionCall
	require.Equal(t, "catalog", call.Name)
	require.EqualValues(t, 2, call.Args["limit"])
	require.EqualValues(t, 15, final.UsageMetadata.TotalTokenCount)
}
