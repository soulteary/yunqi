package types

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResponsesRequestRoundTripPreservesRawToolsAndCacheOptionPresence(t *testing.T) {
	const raw = `{"model":"fixture-model","input":"hello","tools":["web_search",{"type":"function","name":"fixture"},null],"prompt_cache_key":null,"prompt_cache_options":false,"prompt_cache_retention":0}`
	var request ResponsesRequest
	require.NoError(t, json.Unmarshal([]byte(raw), &request))
	require.Len(t, request.RawTools, 3)
	require.Equal(t, "web_search", request.RawTools[0])
	require.Nil(t, request.RawTools[2])
	require.Equal(t, []map[string]interface{}{{"type": "function", "name": "fixture"}}, request.Tools)
	require.Equal(t, json.RawMessage("null"), request.PromptCacheKey)
	require.Equal(t, json.RawMessage("false"), request.PromptCacheOptions)
	require.Equal(t, json.RawMessage("0"), request.PromptCacheRetention)
	request.TransformerMetadata = map[string]interface{}{"internal": "never serialized"}
	encoded, err := json.Marshal(request)
	require.NoError(t, err)
	require.JSONEq(t, raw, string(encoded))
	require.Error(t, json.Unmarshal([]byte(`{"input":"hello","tools":"invalid"}`), &request))
	require.Equal(t, "fixture-model", request.Model)
}

func TestResponsesRequestSynthesizesWireToolsFromTypedTools(t *testing.T) {
	request := ResponsesRequest{Model: "fixture-model", Input: "hello", Tools: []map[string]interface{}{{"type": "function", "name": "fixture"}}}
	encoded, err := json.Marshal(request)
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"fixture-model","input":"hello","tools":[{"type":"function","name":"fixture"}]}`, string(encoded))
	require.Empty(t, request.RawTools)
}

func TestResponsesInputKeepsMalformedLegacyItemsAndNormalizesRecoverableOutputs(t *testing.T) {
	items, err := ParseResponsesInput([]interface{}{
		"ignore non-object",
		map[string]interface{}{"type": "tool_result", "content": map[string]interface{}{"name": "fixture-tool", "content": map[string]interface{}{"output": "nested result"}}},
		map[string]interface{}{"type": "tool_result", "content": map[string]interface{}{"output": "legacy result without ID"}},
		map[string]interface{}{"type": "tool_call", "content": map[string]interface{}{"input": map[string]interface{}{"fixture": true}}},
		map[string]interface{}{"type": "tool_call", "content": map[string]interface{}{"name": "fixture-call", "arguments": `{"typed":false}`}},
	})
	require.NoError(t, err)
	require.Len(t, items, 4)
	require.Equal(t, "function_call_output", items[0].Type)
	require.Equal(t, "fixture-tool", items[0].CallID)
	require.Equal(t, "nested result", items[0].Output)
	require.Equal(t, "tool_result", items[1].Type)
	require.Equal(t, "legacy result without ID", items[1].Output)
	require.Equal(t, "tool_call", items[2].Type)
	require.JSONEq(t, `{"fixture":true}`, items[2].Arguments)
	require.Equal(t, "function_call", items[3].Type)
	require.Equal(t, "fixture-call", items[3].CallID)
	require.JSONEq(t, `{"typed":false}`, items[3].Arguments)
	mapped := ResponsesItemFromMap(map[string]interface{}{"type": "function_call", "encrypted_function_args": []interface{}{"first", 7}})
	require.Empty(t, mapped.EncryptedFunctionArgs)
	_, err = ParseResponsesInput(map[string]interface{}{"invalid": true})
	require.Error(t, err)
}

func TestOpenAIReasoningContentPrefersCanonicalField(t *testing.T) {
	message := OpenAIMessage{ReasoningContent: "canonical", Reasoning: "legacy"}
	require.Equal(t, "canonical", message.GetReasoningContent())
	message.ReasoningContent = ""
	require.Equal(t, "legacy", message.GetReasoningContent())
}
