package converters

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/session"
	"github.com/soulteary/yunqi/internal/types"
)

func TestResponsesToClaudeKeepsCustomCallsAndPromptCacheBoundaries(t *testing.T) {
	history := &session.Session{Messages: []types.ResponsesItem{
		{Type: "reasoning", Summary: "Select the formatting tool."},
		{Type: "custom_tool_call", Name: "format_note", Input: "draft note"},
		{Type: "custom_tool_call_output", Name: "format_note", Output: "formatted note"},
	}}
	input := []types.ResponsesItem{
		{Type: "reasoning", Summary: "Preserve the existing structure."},
		{Type: "message", Role: "user", Content: []interface{}{
			map[string]interface{}{"type": "input_text", "text": "Review the new note.", "cache_control": map[string]interface{}{"type": "ephemeral", "ttl": "1h"}},
			map[string]interface{}{"type": "output_text", "text": ""},
		}},
	}
	messages, instructions, err := ResponsesToClaudeMessages(history, input, "Keep the user's wording.")
	if err != nil || instructions != "Keep the user's wording." || len(messages) != 4 {
		t.Fatalf("Claude conversion = %+v, %q, %v", messages, instructions, err)
	}
	assertClaudeCustomHistory(t, messages[:2])
	thinking, _ := messages[2].Content.([]types.ClaudeContent)
	text, _ := messages[3].Content.([]types.ClaudeContent)
	if len(thinking) != 1 || thinking[0].Type != "thinking" || thinking[0].Thinking != "Preserve the existing structure." ||
		messages[2].Role != "assistant" || messages[3].Role != "user" {
		t.Fatalf("pending reasoning was not kept before the user turn: %+v", messages[2:])
	}
	if len(text) != 1 || text[0].Text != "Review the new note." || text[0].CacheControl == nil ||
		text[0].CacheControl.Type != "ephemeral" || text[0].CacheControl.TTL != "1h" {
		t.Fatalf("nonempty text or cache boundary was lost: %+v", text)
	}
}

func assertClaudeCustomHistory(t *testing.T, messages []types.ClaudeMessage) {
	t.Helper()
	assistant, _ := messages[0].Content.([]types.ClaudeContent)
	if messages[0].Role != "assistant" || len(assistant) != 2 || assistant[0].Type != "thinking" ||
		assistant[1].Type != "tool_use" || assistant[1].Name != "format_note" || assistant[1].ID != "format_note" {
		t.Fatalf("custom tool history = %+v", messages[0])
	}
	user, _ := messages[1].Content.([]types.ClaudeContent)
	if messages[1].Role != "user" || len(user) != 1 || user[0].Type != "tool_result" || user[0].ToolUseID != "format_note" ||
		user[0].Content != "formatted note" {
		t.Fatalf("custom tool result = %+v", messages[1])
	}
}

func TestResponsesToClaudeRejectsMalformedHistoryAndInput(t *testing.T) {
	history := &session.Session{Messages: []types.ResponsesItem{{Type: "text", Role: "user", Content: ""}}}
	if messages, _, err := ResponsesToClaudeMessages(history, "current", ""); err == nil || messages != nil {
		t.Fatalf("malformed stored text = %+v, %v", messages, err)
	}
	if messages, _, err := ResponsesToClaudeMessages(&session.Session{}, 42, ""); err == nil || messages != nil {
		t.Fatalf("malformed current input = %+v, %v", messages, err)
	}
}

func TestClaudeResponseToResponsesPreservesStandaloneThinking(t *testing.T) {
	body, err := JSONToMap([]byte(`{"model":"fixture-claude","content":[null,{"type":"thinking","thinking":"Check the facts"},{"type":"thinking","thinking":""},{"type":"text","text":"The summary is ready."}]}`))
	if err != nil {
		t.Fatal(err)
	}
	response, err := ClaudeResponseToResponses(body, "")
	if err != nil || response.Status != "completed" || response.Model != "fixture-claude" || len(response.Output) != 2 {
		t.Fatalf("converted response = %+v, %v", response, err)
	}
	if response.Output[0].Type != "reasoning" || extractResponsesReasoningText(response.Output[0]) != "Check the facts" ||
		response.Output[1].Content != "The summary is ready." {
		t.Fatalf("converted reasoning or text = %+v", response.Output)
	}
}

func TestOpenAILegacyCompletionPreservesTextAndReasoningUsage(t *testing.T) {
	body, err := JSONToMap([]byte(`{"model":"legacy-fixture","choices":[{"text":"First result"},{"text":"Alternate"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"completion_tokens_details":{"reasoning_tokens":2},"total_tokens":13}}`))
	if err != nil {
		t.Fatal(err)
	}
	response, err := OpenAICompletionsResponseToResponses(body, "")
	if err != nil || response.Model != "legacy-fixture" || response.Status != "completed" || response.ID == "" {
		t.Fatalf("legacy completion metadata = %+v, %v", response, err)
	}
	if len(response.Output) != 1 || response.Output[0].Type != "text" || response.Output[0].Content != "First result" {
		t.Fatalf("legacy completion output = %+v", response.Output)
	}
	if usage := response.Usage; usage.InputTokens != 9 || usage.OutputTokens != 4 || usage.TotalTokens != 13 ||
		usage.OutputTokensDetails == nil || usage.OutputTokensDetails.ReasoningTokens != 2 {
		t.Fatalf("legacy completion usage = %+v", usage)
	}
}

func TestExtractUsageMetricsHandlesGeminiCacheAndClaudeTTL(t *testing.T) {
	for _, sample := range []struct{ prompt, cached, output, input int }{{17, 6, 5, 11}, {3, 6, 5, 0}, {17, 0, 5, 17}} {
		usage := ExtractUsageMetrics(map[string]interface{}{
			"promptTokenCount": int64(sample.prompt), "cachedContentTokenCount": sample.cached, "candidatesTokenCount": float64(sample.output),
		})
		if usage.InputTokens != sample.input || usage.OutputTokens != sample.output || usage.TotalTokens != sample.input+sample.output ||
			usage.CacheReadInputTokens != sample.cached {
			t.Errorf("Gemini cache usage = %+v for %+v", usage, sample)
		}
	}
	for _, ttl := range []string{"5m", "1h"} {
		usage := ExtractUsageMetrics(map[string]interface{}{
			"input_tokens": 10, "output_tokens": 3, "cache_creation_" + ttl + "_input_tokens": 6,
		})
		if usage.CacheTTL != ttl || usage.TotalTokens != 19 {
			t.Errorf("Claude %s cache usage = %+v", ttl, usage)
		}
	}
}

func TestExtractResponsesTextAppendsNewTextToLegacyHistory(t *testing.T) {
	history := &session.Session{Messages: []types.ResponsesItem{
		{Type: "text", Content: "A prior note"},
		{Type: "function_call", Name: "format_note", Arguments: "{}"},
	}}
	const current = `[{"type":"text","content":"A new note"}]`
	var input interface{}
	if err := json.Unmarshal([]byte(current), &input); err != nil {
		t.Fatal(err)
	}
	if text, err := ExtractTextFromResponses(history, input); err != nil || text != "A prior note\nA new note" {
		t.Fatalf("legacy text context = %q, %v", text, err)
	}
	if _, err := ExtractTextFromResponses(history, 42); err == nil || strings.TrimSpace(err.Error()) == "" {
		t.Fatal("malformed input did not yield a parse error")
	}
}
