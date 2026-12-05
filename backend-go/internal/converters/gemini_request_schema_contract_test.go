package converters

import (
	"encoding/json"
	"testing"

	"github.com/soulteary/yunqi/internal/session"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
)

func TestGeminiResponsesConverterPreservesSchemaAndToolHistory(t *testing.T) {
	const schema = `{"type":"object","properties":{"summary":{"type":"string"}},"required":["summary"],"additionalProperties":false}`
	req := &types.ResponsesRequest{
		Model: "gemini-fixture", Instructions: "Return the summary.", MaxTokens: 64, Temperature: 0.3, TopP: 0.8,
		Text:  json.RawMessage(`{"format":{"type":"json_schema","strict":true,"name":"summary","schema":` + schema + `}}`),
		Input: []types.ResponsesItem{{Type: "custom_tool_call_output", CallID: "fixture-1", Output: map[string]any{"summary": "ready"}}},
	}
	sess := &session.Session{Messages: []types.ResponsesItem{
		{Type: "text", Role: "user", Content: "Read the report."},
		{Type: "custom_tool_call", CallID: "fixture-1", Name: "lookup_notes", Input: `{"id":1}`},
	}}
	converter := &GeminiResponsesConverter{}
	converted, err := converter.ToProviderRequest(sess, req)
	require.NoError(t, err)
	gemini, ok := converted.(*types.GeminiRequest)
	require.True(t, ok)
	assertGeminiResponseSchema(t, gemini, schema)
	assertGeminiSchemaToolHistory(t, gemini)
}

func assertGeminiResponseSchema(t *testing.T, gemini *types.GeminiRequest, schema string) {
	t.Helper()
	instruction := gemini.SystemInstruction
	require.NotNil(t, instruction)
	require.Equal(t, "Return the summary.", instruction.Parts[0].Text)
	generation := gemini.GenerationConfig
	require.NotNil(t, generation)
	require.Equal(t, "application/json", generation.ResponseMimeType)
	require.JSONEq(t, schema, string(generation.ResponseJSONSchema))
	require.Equal(t, 64, generation.MaxOutputTokens)
	require.NotNil(t, generation.Temperature)
	require.Equal(t, 0.3, *generation.Temperature)
	require.NotNil(t, generation.TopP)
	require.Equal(t, 0.8, *generation.TopP)
}

func assertGeminiSchemaToolHistory(t *testing.T, gemini *types.GeminiRequest) {
	t.Helper()
	require.Len(t, gemini.Contents, 3)
	require.Equal(t, "Read the report.", gemini.Contents[0].Parts[0].Text)
	call := gemini.Contents[1].Parts[0].FunctionCall
	require.NotNil(t, call)
	require.Equal(t, "lookup_notes", call.Name)
	require.Equal(t, "fixture-1", call.ID)
	require.Equal(t, types.DummyThoughtSignature, call.ThoughtSignature)
	result := gemini.Contents[2].Parts[0].FunctionResponse
	require.NotNil(t, result)
	require.Equal(t, call.Name, result.Name)
	require.Equal(t, call.ID, result.ID)
	require.Equal(t, map[string]any{"summary": "ready"}, result.Response)
}

func TestGeminiResponsesConverterRejectsInvalidSchemaAndInput(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		req           types.ResponsesRequest
	}{
		{"unsupported schema mode", "cannot be represented by Gemini", types.ResponsesRequest{Input: "fixture", Text: json.RawMessage(`{"format":{"type":"custom_mode"}}`)}},
		{"schema must be an object", "requires an object schema", types.ResponsesRequest{Input: "fixture", Text: json.RawMessage(`{"format":{"type":"json_schema","schema":[]}}`)}},
		{"malformed text JSON", "error calling MarshalJSON", types.ResponsesRequest{Input: "fixture", Text: json.RawMessage(`{"format":`)}},
		{"invalid input container", "input", types.ResponsesRequest{Input: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := (&GeminiResponsesConverter{}).ToProviderRequest(&session.Session{}, &tc.req)
			require.ErrorContains(t, err, tc.message)
			require.Nil(t, result)
		})
	}
}
