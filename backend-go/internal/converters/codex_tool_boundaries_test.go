package converters

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCodexToolChoiceMapsProxyNames(t *testing.T) {
	ctx := BuildCodexToolContext([]map[string]any{
		{"type": "custom", "name": "annotate"},
		{"type": "custom", "name": "apply_patch"},
	})
	for _, tc := range []struct {
		name   string
		input  map[string]any
		output any
	}{
		{
			name:   "nested namespace function",
			input:  map[string]any{"type": "function", "function": map[string]any{"namespace": "catalog", "name": "lookup"}},
			output: map[string]any{"type": "function", "function": map[string]any{"name": "catalog__lookup"}},
		},
		{
			name:   "raw custom function",
			input:  map[string]any{"type": "custom", "name": "annotate"},
			output: map[string]any{"type": "function", "function": map[string]any{"name": "annotate"}},
		},
		{
			name:   "patch batch",
			input:  map[string]any{"type": "custom", "name": "apply_patch"},
			output: map[string]any{"type": "function", "function": map[string]any{"name": "apply_patch_batch"}},
		},
		{
			name:   "unknown custom tool",
			input:  map[string]any{"type": "custom", "name": "unknown"},
			output: nil,
		},
		{
			name:   "unnamed custom choice",
			input:  map[string]any{"type": "custom"},
			output: map[string]any{"type": "custom"},
		},
		{
			name:   "required mode",
			input:  map[string]any{"type": "required"},
			output: map[string]any{"type": "required"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.output, ConvertToolChoiceForCodex(tc.input, ctx))
		})
	}
}

func TestCodexToolSearchRetainsUnstructuredArguments(t *testing.T) {
	ctx := BuildCodexToolContextFromRaw([]any{"tool_search"})
	for _, tc := range []struct {
		name, input, arguments string
	}{
		{"empty query", "  ", `{}`},
		{"plain query", "  find references  ", `{"query":"find references"}`},
		{"existing limit", `{"limit":3,"input":"preserve text"}`, `{"limit":3,"input":"preserve text"}`},
		{"non-JSON nested input", `{"input":"preserve text"}`, `{"input":"preserve text"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := &types.ResponsesResponse{Output: []types.ResponsesItem{
				{Type: "function_call", CallID: "search", Name: "tool_search", Arguments: tc.input},
			}}
			ctx.RemapCustomToolCallsInResponse(response)
			require.Len(t, response.Output, 1)
			item := response.Output[0]
			require.Equal(t, "tool_search_call", item.Type)
			assert.Equal(t, "search", item.CallID)
			assert.Equal(t, "client", item.Execution)
			assert.JSONEq(t, tc.arguments, item.Arguments)
		})
	}
}

func TestChatConversionRemapsNamespacedFunctionAndFillsEmptyArguments(t *testing.T) {
	original := []byte(`{
		"model":"chat-model","transformer_metadata":{"codex_tool_compat_enabled":true},
		"tools":[{"type":"namespace","name":"catalog","tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}]}]
	}`)
	chunks := []string{
		`data: {"id":"chat_lookup","choices":[{"delta":{"reasoning_content":"Review catalog"}}]}`,
		`data: {"choices":[{"delta":{"content":"Looking up the book"}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":1,"id":"lookup","function":{"name":"catalog__lookup"}},{"index":0,"id":"summary","function":{"name":"summarize"}}]}}]}`,
	}
	ctx := context.Background()
	var state any
	for _, chunk := range chunks {
		ConvertOpenAIChatToResponses(ctx, "", original, nil, []byte(chunk), &state)
	}
	events := ConvertOpenAIChatToResponses(ctx, "", original, nil, []byte("data: [DONE]"), &state)
	require.NotEmpty(t, events)
	_, data, ok := strings.Cut(events[len(events)-1], "\ndata: ")
	require.True(t, ok)
	streamed := gjson.Get(data, "response")
	reply := []byte(`{"id":"chat_lookup","choices":[{"message":{
		"reasoning_content":"Review catalog","content":"Looking up the book",
		"tool_calls":[{"id":"summary","function":{"name":"summarize"}},{"id":"lookup","function":{"name":"catalog__lookup"}}]
	}}]}`)
	nonstream := ConvertOpenAIChatToResponsesNonStream(ctx, "", original, nil, reply, nil)

	for _, result := range []gjson.Result{streamed, gjson.Parse(nonstream)} {
		output := result.Get("output").Array()
		require.Len(t, output, 4)
		assert.Equal(t, "Review catalog", output[0].Get("summary.0.text").String())
		assert.Equal(t, "Looking up the book", output[1].Get("content.0.text").String())
		assert.Equal(t, "summarize", output[2].Get("name").String())
		assert.Equal(t, "lookup", output[3].Get("name").String())
		assert.Equal(t, "catalog", output[3].Get("namespace").String())
		assert.Equal(t, "lookup", output[3].Get("call_id").String())
		assert.JSONEq(t, `{}`, output[3].Get("arguments").String())
	}
}

func TestApplyPatchProxyArgumentsPreserveOuterPathAndNestedContent(t *testing.T) {
	params, err := json.Marshal(map[string]any{
		"path":  "README.md",
		"input": `{"path":"draft.md","content":"Library catalog"}`,
	})
	require.NoError(t, err)
	want := "*** Begin Patch\n*** Add File: README.md\n+Library catalog\n*** End Patch"
	assert.Equal(t, want, ApplyPatchInputFromProxyArguments(string(params), "add_file"))
	assert.Equal(t, want, NormalizeApplyPatchInput("*** Begin Patch\n*** Add File: README.md\n+Library catalog\n+*** End Patch"))
	assert.Equal(t, want, NormalizeApplyPatchInput("*** Begin Patch\n*** Add File: README.md\n+Library catalog\n"))
	assert.Equal(t, "unstructured arguments", ApplyPatchInputFromProxyArguments("unstructured arguments", "add_file"))
	assert.Equal(t, `{"path":"README.md"}`, ApplyPatchInputFromProxyArguments(`{"path":"README.md"}`, ""))

	input := `{"operations":[]}`
	assert.Equal(t, input, ApplyPatchInputFromProxyArguments(input, "batch"))
	assert.Equal(t, "literal patch input", ApplyPatchInputFromProxyArguments(`{"input":"literal patch input"}`, ""))
}
