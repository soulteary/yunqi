package responses

import (
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
)

func TestCompactTranscriptPreservesTypedAndStructuredToolText(t *testing.T) {
	for _, tc := range []struct {
		name string
		item types.ResponsesItem
		want string
	}{
		{name: "typed assistant blocks", item: types.ResponsesItem{Type: "message", Role: "assistant",
			Content: []types.ContentBlock{{Type: "output_text", Text: "first"}, {Type: "output_text"}, {Type: "output_text", Text: "last"}}}, want: "[Assistant]\nfirst\nlast"},
		{name: "arguments from input", item: types.ResponsesItem{Type: "function_call", Name: "fixture-tool", Input: "typed argument"},
			want: "  -> Tool Call: fixture-tool(typed argument)"},
		{name: "tool result with text", item: types.ResponsesItem{Type: "function_call_output", Output: map[string]interface{}{"text": "fixture text", "output": "secondary"}},
			want: "  -> Tool Result: fixture text"},
		{name: "tool result with output", item: types.ResponsesItem{Type: "function_call_output", Output: map[string]interface{}{"output": "fixture output"}},
			want: "  -> Tool Result: fixture output"},
		{name: "structured tool result", item: types.ResponsesItem{Type: "function_call_output", Output: map[string]interface{}{"items": 2}},
			want: `  -> Tool Result: {"items":2}`},
		{name: "numeric tool result", item: types.ResponsesItem{Type: "function_call_output", Output: 42}, want: "  -> Tool Result: 42"},
		{name: "mixed tool result blocks", item: types.ResponsesItem{Type: "function_call_output",
			Output: []interface{}{"ignored", map[string]interface{}{"type": "provider_extension", "text": "extension text"}}}, want: "  -> Tool Result: extension text"},
		{name: "absent tool result", item: types.ResponsesItem{Type: "function_call_output"}},
		{name: "non-text message omitted", item: types.ResponsesItem{Type: "message", Role: "user", Content: 42}},
		{name: "provider item with text", item: types.ResponsesItem{Type: "provider_extension", Content: "extension text"}, want: "[provider_extension]\nextension text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, formatItemsAsTranscript([]types.ResponsesItem{tc.item}))
		})
	}
}

func TestCompactTaskClassUsesCharacterBoundaries(t *testing.T) {
	for _, tc := range []struct {
		length int
		want   string
	}{
		{10_000, "lightweight"},
		{10_001, "worker"},
		{100_000, "worker"},
		{100_001, "long_context"},
	} {
		assert.Equal(t, tc.want, inferCompactTaskClass(strings.Repeat("文", tc.length)))
	}
}

func TestCompactOutputKeepsUsableFallbackMessageAndUnrecognizedPayloads(t *testing.T) {
	const mixed = `{"id":"resp_fixture","output":[{"type":"reasoning","id":"private"},{"type":"message","role":"user","content":"fixture summary"}]}`
	assert.JSONEq(t, `{"id":"resp_fixture","output":[{"type":"message","role":"user","content":"fixture summary"}]}`, string(normalizeCompactResponseBody([]byte(mixed))))

	for _, unchanged := range []string{`{"output":[{"type":"reasoning","id":"r"},{"type":"compaction","encrypted_content":"fixture summary"}]}`, "non-JSON fixture", `{"summary":"legacy fixture"}`} {
		assert.Equal(t, unchanged, string(normalizeCompactResponseBody([]byte(unchanged))))
	}
	assert.Equal(t, "plain text summary", compactSummaryTextFromOutput([]types.ResponsesItem{{Type: "text", Content: "plain text summary"}}))
	assert.Equal(t, "saved compact summary", compactSummaryTextFromOutput([]types.ResponsesItem{{Type: "compaction_summary", EncryptedContent: "saved compact summary"}}))
}
