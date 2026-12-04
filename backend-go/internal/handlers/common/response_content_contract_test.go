package common

import (
	"encoding/json"
	"testing"

	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponsesEmptyCheckUsesDecodedSummaryAndContent(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		empty        bool
	}{
		{name: "content fragments", output: `[{"type":"message","content":[null,{"type":"output_text","text":"fixture text"}]}]`},
		{name: "string summary", output: `[{"type":"message","summary":"fixture summary"}]`},
		{name: "summary fragments", output: `[{"type":"message","summary":[null,{"type":"summary_text","text":"fixture summary"}]}]`},
		{name: "summary nontext fragment", output: `[{"type":"message","summary":[{"type":"image","url":"https://example.test/fixture"}]}]`},
		{name: "placeholder summary", output: `[{"type":"message","summary":[null,{"type":"summary_text","text":""}]}]`, empty: true},
		{name: "opaque tool input", output: `[{"type":"computer_call","input":"fixture action"}]`},
		{name: "malformed named tool input", output: `[{"type":"computer_call","name":"Read","arguments":"partial"}]`, empty: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var payload types.ResponsesResponse
			require.NoError(t, json.Unmarshal([]byte(`{"output":`+tc.output+`}`), &payload))
			assert.Equal(t, tc.empty, IsResponsesResponseEmpty(&payload))
		})
	}
}

func TestGeminiEmptyCheckDistinguishesThoughtsAndMedia(t *testing.T) {
	for _, tc := range []struct {
		name, parts string
		empty       bool
	}{
		{name: "thought only", parts: `[{"thought":true,"text":"fixture internal text"}]`, empty: true},
		{name: "unnamed function only", parts: `[{"functionCall":{"name":" ","args":{"field":"fixture"}}}]`, empty: true},
		{name: "inline media", parts: `[{"inlineData":{"mimeType":"image/png","data":"AA=="}}]`},
		{name: "file media", parts: `[{"fileData":{"mimeType":"image/png","fileUri":"https://example.test/fixture"}}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var payload types.GeminiResponse
			require.NoError(t, json.Unmarshal([]byte(`{"candidates":[{"content":{"parts":`+tc.parts+`}}]}`), &payload))
			assert.Equal(t, tc.empty, IsGeminiResponseEmpty(&payload))
		})
	}
}

func TestChatEmptyCheckSkipsInvalidChoicesAndKeepsMedia(t *testing.T) {
	for _, tc := range []struct {
		name, choices string
		empty         bool
	}{
		{name: "non-object or empty choices", choices: `[null,{}, {"message":{"content":[null,{"type":"text","text":""}]}}]`, empty: true},
		{name: "legacy delta", choices: `[null,{"delta":{"content":"fixture text"}}]`},
		{name: "image-only response", choices: `[{"message":{"content":[null,{"type":"image_url","image_url":{"url":"https://example.test/fixture"}}]}}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var payload map[string]any
			require.NoError(t, json.Unmarshal([]byte(`{"choices":`+tc.choices+`}`), &payload))
			assert.Equal(t, tc.empty, IsChatResponseEmpty(payload))
		})
	}
}
