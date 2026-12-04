package utils

import (
	"encoding/json"
	"testing"

	"github.com/soulteary/yunqi/internal/types"
)

func TestEstimateResponseTokensCountsTextAndToolInput(t *testing.T) {
	const message = "A summary for the requested document."
	const toolInput = `{"document":"chapter one"}`
	cases := []struct {
		name    string
		content any
		want    int
	}{
		{"missing response", nil, 0},
		{"plain text", message, EstimateTokens(message)},
		{"content blocks and tool input", []any{
			map[string]any{"type": "text", "text": message},
			map[string]any{"type": "tool_use", "input": map[string]any{"document": "chapter one"}},
			map[string]any{"type": "text", "text": 42},
			"unstructured entry",
		}, EstimateTokens(message) + EstimateTokens(toolInput)},
		{"structured fallback", map[string]any{"document": "chapter one"}, EstimateTokens(toolInput)},
		{"unsupported fallback", func() {}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EstimateResponseTokens(tc.content); got != tc.want {
				t.Errorf("estimated response tokens = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestResponsesOutputTokensCountToolFieldsOnce(t *testing.T) {
	const callID = "call-fixture"
	const toolArguments = `{"query":"release notes"}`
	const toolOutput = `{"result":"View the latest release notes."}`
	const shadowContent = "Compatibility fields must not be counted again."
	items := []struct {
		name string
		item types.ResponsesItem
		want int
	}{
		{
			name: "function call segmented arguments",
			item: types.ResponsesItem{
				Type: "function_call", CallID: callID, Name: "lookup", Arguments: toolArguments,
				EncryptedFunctionArgs: []string{"aba bcb", "cd e"},
				Content:               shadowContent,
				ToolUse:               &types.ToolUse{Name: "legacy", Input: shadowContent},
			},
			want: EstimateTokens(callID) + EstimateTokens("lookup") + 2 + EstimateTokens(toolArguments) + 6,
		},
		{
			name: "function output object",
			item: types.ResponsesItem{
				Type: "function_call_output", CallID: callID, Content: shadowContent,
				Output: map[string]any{"result": "View the latest release notes."},
			},
			want: EstimateTokens(callID) + EstimateTokens(toolOutput),
		},
		{
			name: "custom tool result",
			item: types.ResponsesItem{
				Type: "custom_tool_result", CallID: callID, Name: "lookup", Namespace: "documents",
				Input: toolArguments, Output: "found", Content: shadowContent,
			},
			want: EstimateTokens(callID) + EstimateTokens("lookup") + 2 + EstimateTokens("documents") +
				EstimateTokens(toolArguments) + EstimateTokens("found"),
		},
		{
			name: "tool search catalog",
			item: types.ResponsesItem{
				Type: "tool_search_result", CallID: callID, Arguments: toolArguments,
				Tools: []any{map[string]any{"name": "lookup"}},
			},
			want: EstimateTokens(callID) + EstimateTokens(toolArguments) + EstimateTokens(`{"name":"lookup"}`) + 8,
		},
		{
			name: "web search lifecycle",
			item: types.ResponsesItem{
				Type: "web_search_call", CallID: callID, Name: "index", Arguments: toolArguments,
				Input: "documentation", Output: "found", Status: "completed", Execution: "server",
			},
			want: EstimateTokens(callID) + EstimateTokens("index") + 2 + EstimateTokens(toolArguments) +
				EstimateTokens("documentation") + EstimateTokens("found") + EstimateTokens("completed") +
				EstimateTokens("server"),
		},
		{
			name: "unknown response item",
			item: types.ResponsesItem{Type: "vendor_extension", Content: "notes"},
			want: EstimateTokens(`{"type":"vendor_extension","content":"notes"}`),
		},
	}
	for _, tc := range items {
		t.Run(tc.name, func(t *testing.T) {
			typed := []types.ResponsesItem{tc.item}
			if got := EstimateResponsesOutputTokens(typed); got != tc.want {
				t.Errorf("typed output tokens = %d, want %d", got, tc.want)
			}
			if got := EstimateResponsesOutputTokens(responseOutputWireItems(t, typed)); got != tc.want {
				t.Errorf("wire output tokens = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestResponsesOutputTokensFallsBackForUntypedOutput(t *testing.T) {
	cases := []struct {
		name   string
		output any
		want   int
	}{
		{"array without item objects", []any{true, 42, "unknown"}, 0},
		{"untyped object", map[string]any{"result": "notes"}, EstimateTokens(`{"result":"notes"}`)},
		{"unsupported value", func() {}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EstimateResponsesOutputTokens(tc.output); got != tc.want {
				t.Errorf("untyped output tokens = %d, want %d", got, tc.want)
			}
		})
	}
}

func responseOutputWireItems(t *testing.T, typed []types.ResponsesItem) []any {
	t.Helper()
	encoded, err := json.Marshal(typed)
	if err != nil {
		t.Fatal(err)
	}
	var wire []any
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	return wire
}
