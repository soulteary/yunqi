package converters

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/types"
)

func TestGeminiRequestPreservesInstructionsReasoningAndToolResultOrdering(t *testing.T) {
	const body = `{
		"systemInstruction":{"parts":[{"text":"Keep the section headings."},{"text":"Prefer concise summaries."}]},
		"generationConfig":{"maxOutputTokens":32,"temperature":0.25,"topP":0.75,"topK":8,"stopSequences":["END"]},
		"contents":[
			{"role":"model","parts":[
				{"text":"Review the source note.","thought":true},
				{"text":"I'll look up the note."},
				{"functionCall":{"id":"lookup_1","name":"lookup","args":{"key":"summary"}}}
			]},
			{"role":"user","parts":[
				{"functionResponse":{"id":"lookup_1","name":"lookup","response":{"note":"Lookup result"}}},
				{"text":"Use the result in the summary."}
			]}
		]
	}`
	var request types.GeminiRequest
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatal(err)
	}
	claude, err := GeminiToClaudeRequest(&request, "claude-fixture")
	if err != nil {
		t.Fatal(err)
	}
	assertGeminiToClaudeRouting(t, claude)
	openai, err := GeminiToOpenAIRequest(&request, "openai-fixture")
	if err != nil {
		t.Fatal(err)
	}
	assertGeminiToChatRouting(t, openai)
}

func assertGeminiToClaudeRouting(t *testing.T, request map[string]interface{}) {
	t.Helper()
	assertGeminiGenerationSettings(t, request, map[string]interface{}{
		"system": "Keep the section headings.\nPrefer concise summaries.", "model": "claude-fixture",
		"max_tokens": 32, "temperature": 0.25, "top_p": 0.75, "top_k": 8, "stop_sequences": []string{"END"},
	})
	messages, _ := request["messages"].([]map[string]interface{})
	if len(messages) != 2 || messages[0]["role"] != "assistant" || messages[1]["role"] != "user" {
		t.Fatalf("Claude message roles = %+v", messages)
	}
	assistant, _ := messages[0]["content"].([]map[string]interface{})
	if len(assistant) != 3 || assistant[0]["type"] != "thinking" || assistant[0]["thinking"] != "Review the source note." ||
		assistant[1]["type"] != "text" || assistant[2]["type"] != "tool_use" || assistant[2]["id"] != "lookup_1" {
		t.Fatalf("Claude mixed assistant turn = %+v", assistant)
	}
	user, _ := messages[1]["content"].([]map[string]interface{})
	if len(user) != 2 || user[0]["type"] != "tool_result" || user[0]["tool_use_id"] != "lookup_1" ||
		user[1]["text"] != "Use the result in the summary." {
		t.Fatalf("Claude tool result and user instruction = %+v", user)
	}
}

func assertGeminiToChatRouting(t *testing.T, request map[string]interface{}) {
	t.Helper()
	assertGeminiGenerationSettings(t, request, map[string]interface{}{
		"model": "openai-fixture", "max_tokens": 32, "temperature": 0.25, "top_p": 0.75, "stop": []string{"END"},
	})
	messages, _ := request["messages"].([]map[string]interface{})
	if len(messages) != 4 || messages[0]["role"] != "system" || messages[0]["content"] != "Keep the section headings.\nPrefer concise summaries." {
		t.Fatalf("OpenAI system instruction and message sequence = %+v", messages)
	}
	if messages[1]["role"] != "assistant" || messages[1]["reasoning_content"] != "Review the source note." ||
		messages[1]["content"] != "I'll look up the note." {
		t.Errorf("OpenAI assistant text/reasoning split = %+v", messages[1])
	}
	result, _ := messages[2]["content"].(string)
	if messages[2]["role"] != "tool" || messages[2]["tool_call_id"] != "lookup_1" || !strings.Contains(result, "Lookup result") ||
		messages[3]["role"] != "user" || messages[3]["content"] != "Use the result in the summary." {
		t.Fatalf("OpenAI tool result and follow-up order = %+v", messages[2:])
	}
}

func TestGeminiResponseConversionPreservesProviderTokenAccounting(t *testing.T) {
	for _, tc := range []struct {
		name, source, text, finish string
		prompt, cached, output     int
		convert                    func(map[string]interface{}) (*types.GeminiResponse, error)
	}{
		{"Anthropic cache", `{"content":[{"type":"thinking","thinking":"Compare the notes."},{"type":"text","text":"Claude sample"}],"stop_reason":"max_tokens","usage":{"input_tokens":7,"cache_read_input_tokens":11,"output_tokens":3}}`,
			"Claude sample", "MAX_TOKENS", 18, 11, 3, ClaudeResponseToGemini},
		{"OpenAI usage", `{"choices":[{"message":{"role":"assistant","content":"OpenAI sample"},"finish_reason":"stop"}],"usage":{"prompt_tokens":18,"completion_tokens":3}}`,
			"OpenAI sample", "STOP", 18, 0, 3, OpenAIResponseToGemini},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := JSONToMap([]byte(tc.source))
			if err != nil {
				t.Fatal(err)
			}
			response, err := tc.convert(raw)
			if err != nil || len(response.Candidates) != 1 {
				t.Fatalf("Gemini response = %+v, %v", response, err)
			}
			candidate := response.Candidates[0]
			parts := candidate.Content.Parts
			if candidate.FinishReason != tc.finish || len(parts) == 0 || parts[len(parts)-1].Text != tc.text {
				t.Fatalf("converted candidate = %+v", candidate)
			}
			if tc.cached != 0 && (len(parts) != 2 || !parts[0].Thought || parts[0].Text != "Compare the notes.") {
				t.Fatalf("Claude reasoning was not translated to a Gemini thought part: %+v", parts)
			}
			assertGeminiProviderUsage(t, response.UsageMetadata, tc.prompt, tc.cached, tc.output)
		})
	}
}

func assertGeminiGenerationSettings(t *testing.T, request, expected map[string]interface{}) {
	t.Helper()
	for key, want := range expected {
		if got := request[key]; !reflect.DeepEqual(got, want) {
			t.Errorf("generation setting %s = %v, want %v", key, got, want)
		}
	}
}

func assertGeminiProviderUsage(t *testing.T, usage *types.GeminiUsageMetadata, prompt, cached, output int) {
	t.Helper()
	if usage == nil || usage.PromptTokenCount != prompt || usage.CachedContentTokenCount != cached ||
		usage.CandidatesTokenCount != output || usage.TotalTokenCount != prompt+output {
		t.Fatalf("Gemini usage = %+v", usage)
	}
}
