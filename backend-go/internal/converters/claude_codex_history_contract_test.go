package converters

import (
	"encoding/json"
	"testing"

	"github.com/soulteary/yunqi/internal/session"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestClaudeCodexConverterCarriesToolSearchResultsAndNamespacedHistory(t *testing.T) {
	namespace := map[string]any{
		"type": "namespace", "name": "notes",
		"tools": []any{map[string]any{"type": "function", "name": "lookup", "parameters": map[string]any{"type": "object"}}},
	}
	sess := &session.Session{Messages: []types.ResponsesItem{
		{Type: "tool_search_call", CallID: "fixture-search", Arguments: `{"query":"notes"}`},
		{Type: "tool_search_output", CallID: "fixture-search", Tools: []any{namespace}},
		{Type: "function_call", CallID: "fixture-call", Namespace: "notes", Name: "lookup", Arguments: `{"record":"fixture"}`},
		{Type: "function_call_output", CallID: "fixture-call", Output: "fixture result"},
	}}
	req := &types.ResponsesRequest{
		Model: "claude-fixture", Input: "Summarize the note.", Instructions: "Use short paragraphs.",
		RawTools:            []any{map[string]any{"type": "tool_search", "execution": "client"}},
		ToolChoice:          map[string]any{"type": "function", "namespace": "notes", "name": "lookup"},
		TransformerMetadata: map[string]any{"codex_tool_compat_enabled": true},
	}
	converted := claudeCodexFixtureRequest(t, sess, req)
	require.JSONEq(t, `["tool_search","notes__lookup"]`, converted.Get("tools.#.name").Raw)
	require.JSONEq(t, `{"type":"tool","name":"notes__lookup"}`, converted.Get("tool_choice").Raw)
	require.Contains(t, converted.Get("messages").Raw, `"name":"tool_search"`)
	require.Contains(t, converted.Get("messages").Raw, `"name":"notes__lookup"`)
	require.Contains(t, converted.Get("messages").Raw, "fixture result")
	require.Contains(t, converted.Get("messages").Raw, "Summarize the note.")
	require.Equal(t, "tool_search_call", sess.Messages[0].Type)
	require.Equal(t, "notes", sess.Messages[2].Namespace)
}

func TestClaudeCodexConverterMapsChoiceWithOrdinaryTools(t *testing.T) {
	for _, tc := range []struct {
		name   string
		choice any
		want   string
	}{
		{"required", "required", `{"type":"any"}`},
		{"automatic", "auto", `{"type":"auto"}`},
		{"disabled", "none", `{"type":"none"}`},
		{"explicit function", map[string]any{"type": "function", "name": "lookup"}, `{"type":"tool","name":"lookup"}`},
		{"unknown custom function", map[string]any{"type": "custom", "name": "missing"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &types.ResponsesRequest{
				Model: "claude-fixture", Input: "Read the note.", ToolChoice: tc.choice,
				Tools:               []map[string]any{{"type": "function", "name": "lookup", "parameters": map[string]any{"type": "object"}}},
				TransformerMetadata: map[string]any{"codex_tool_compat_enabled": true},
			}
			converted := claudeCodexFixtureRequest(t, &session.Session{}, req)
			require.Equal(t, "lookup", converted.Get("tools.0.name").String())
			if tc.want == "" {
				require.False(t, converted.Get("tool_choice").Exists())
				return
			}
			require.JSONEq(t, tc.want, converted.Get("tool_choice").Raw)
		})
	}
}

func TestClaudeCodexConverterRejectsInvalidHistoryBeforeMappingTools(t *testing.T) {
	req := &types.ResponsesRequest{
		Model: "claude-fixture", Input: true,
		TransformerMetadata: map[string]any{"codex_tool_compat_enabled": true},
	}
	result, err := (&ClaudeConverter{}).ToProviderRequest(&session.Session{}, req)
	require.ErrorContains(t, err, "input")
	require.Nil(t, result)
}

func claudeCodexFixtureRequest(t *testing.T, sess *session.Session, request *types.ResponsesRequest) gjson.Result {
	t.Helper()
	converted, err := (&ClaudeConverter{}).ToProviderRequest(sess, request)
	require.NoError(t, err)
	raw, err := json.Marshal(converted)
	require.NoError(t, err)
	return gjson.ParseBytes(raw)
}

func TestClaudeCodexConverterReusesPriorCustomToolContext(t *testing.T) {
	custom := map[string]any{"type": "custom", "name": "find_note", "format": map[string]any{"type": "text"}}
	contextFromPreviousRequest := BuildCodexToolContextFromRaw([]any{custom})
	sess := &session.Session{Messages: []types.ResponsesItem{
		{Type: "custom_tool_call", CallID: "fixture-custom", Name: "find_note", Input: "summary"},
		{Type: "custom_tool_call_output", CallID: "fixture-custom", Output: "found the note"},
	}}
	req := &types.ResponsesRequest{
		Model: "claude-fixture", Input: "Read the note.",
		RawTools: []any{custom}, ToolChoice: map[string]any{"type": "custom", "name": "find_note"},
		TransformerMetadata: map[string]any{
			"codex_tool_compat_enabled": true,
			"codex_tool_context":        contextFromPreviousRequest,
		},
	}
	converted := claudeCodexFixtureRequest(t, sess, req)
	require.JSONEq(t, `{"type":"tool","name":"find_note"}`, converted.Get("tool_choice").Raw)
	require.Contains(t, converted.Get("messages").Raw, `"input":"summary"`)
	require.Contains(t, converted.Get("messages").Raw, "found the note")
	ctx, ok := req.TransformerMetadata["codex_tool_context"].(CodexToolContext)
	require.True(t, ok)
	require.Equal(t, contextFromPreviousRequest.CustomTools["find_note"], ctx.CustomTools["find_note"])
}
