package converters

import (
	"encoding/json"
	"testing"

	"github.com/soulteary/yunqi/internal/session"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenAIChatConverterPreservesTypedOutputSettings(t *testing.T) {
	req := &types.ResponsesRequest{
		Model:              "chat-model",
		Input:              "Classify this book",
		Text:               json.RawMessage(`{"format":{"type":"json_schema","name":"book","schema":{"type":"object","required":["genre"]}}}`),
		FrequencyPenalty:   0.25,
		PresencePenalty:    -0.5,
		TopP:               0.8,
		Stop:               []string{"END"},
		User:               "reader",
		PromptCacheOptions: json.RawMessage(`{"prewarm":false}`),
	}
	result, err := (&OpenAIChatConverter{}).ToProviderRequest(&session.Session{}, req)
	require.NoError(t, err)
	wire := result.(map[string]any)
	assert.JSONEq(t, `{"type":"json_schema","json_schema":{"name":"book","schema":{"type":"object","required":["genre"]}}}`, string(wire["response_format"].(json.RawMessage)))
	assert.Equal(t, 0.25, wire["frequency_penalty"])
	assert.Equal(t, -0.5, wire["presence_penalty"])
	assert.Equal(t, 0.8, wire["top_p"])
	assert.Equal(t, []string{"END"}, wire["stop"])
	assert.Equal(t, "reader", wire["user"])
	assert.JSONEq(t, `{"prewarm":false}`, string(wire["prompt_cache_options"].(json.RawMessage)))
}

func TestOpenAIChatConverterMapsTypedFunctionChoice(t *testing.T) {
	nested := map[string]any{"type": "function", "function": map[string]any{"name": "lookup"}}
	invalid := map[string]any{"type": "function"}
	for _, tc := range []struct {
		name   string
		choice map[string]any
		want   map[string]any
	}{
		{name: "flat Responses choice", choice: map[string]any{"type": "function", "name": "lookup"}, want: nested},
		{name: "existing Chat choice", choice: nested, want: nested},
		{name: "unnamed function", choice: invalid, want: invalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parallel := false
			req := &types.ResponsesRequest{
				Input:             "Find this book",
				Tools:             []map[string]any{{"type": "function", "name": "lookup", "parameters": map[string]any{"type": "object"}}},
				ToolChoice:        tc.choice,
				ParallelToolCalls: &parallel,
			}
			result, err := (&OpenAIChatConverter{}).ToProviderRequest(&session.Session{}, req)
			require.NoError(t, err)
			wire := result.(map[string]any)
			assert.Equal(t, tc.want, wire["tool_choice"])
			assert.Equal(t, false, wire["parallel_tool_calls"])
		})
	}
}

func TestOpenAIConvertersReturnInvalidRequestErrors(t *testing.T) {
	sess := &session.Session{}
	chat := &OpenAIChatConverter{}
	legacy := &OpenAICompletionsConverter{}

	result, err := chat.ToProviderRequest(sess, &types.ResponsesRequest{Input: 12})
	require.Error(t, err)
	assert.Nil(t, result)

	result, err = legacy.ToProviderRequest(sess, &types.ResponsesRequest{Input: 12})
	require.Error(t, err)
	assert.Nil(t, result)

	result, err = chat.ToProviderRequest(sess, &types.ResponsesRequest{Input: "hello", Text: json.RawMessage(`{`)})
	require.Error(t, err)
	assert.Nil(t, result)
}

func TestOpenAICompletionsConverterBuildsPromptAndCopiesGenerationSettings(t *testing.T) {
	sess := &session.Session{Messages: []types.ResponsesItem{
		{Type: "text", Content: "Earlier question"},
		{Type: "reasoning", Content: "Intermediate thought"},
		{Type: "text", Content: "Earlier answer"},
	}}
	req := &types.ResponsesRequest{
		Model:            "legacy-model",
		Instructions:     "Continue the story",
		Input:            "Next chapter",
		Stream:           true,
		MaxTokens:        40,
		Temperature:      0.5,
		TopP:             0.8,
		FrequencyPenalty: 0.2,
		PresencePenalty:  -0.1,
		Stop:             []string{"END"},
		User:             "reader",
	}
	legacy := &OpenAICompletionsConverter{}
	result, err := legacy.ToProviderRequest(sess, req)
	require.NoError(t, err)
	want := map[string]any{
		"model": "legacy-model", "prompt": "Continue the story\n\nEarlier question\nEarlier answer\nNext chapter", "stream": true,
		"max_tokens": 40, "temperature": 0.5, "top_p": 0.8, "frequency_penalty": 0.2,
		"presence_penalty": -0.1, "stop": []string{"END"}, "user": "reader",
	}
	assert.Equal(t, want, result)
	assert.Equal(t, "OpenAI Completions", legacy.GetProviderName())
}

func TestOpenAIConvertersMapProviderResponses(t *testing.T) {
	usage := map[string]any{"prompt_tokens": 8, "completion_tokens": 3, "total_tokens": 11}
	chat, err := (&OpenAIChatConverter{}).FromProviderResponse(map[string]any{
		"model":   "chat-model",
		"choices": []any{map[string]any{"message": map[string]any{"content": "Chat result"}}},
		"usage":   usage,
	}, "session")
	require.NoError(t, err)
	require.Len(t, chat.Output, 1)
	assert.Equal(t, "chat-model", chat.Model)
	assert.Equal(t, "completed", chat.Status)
	assert.Equal(t, 11, chat.Usage.TotalTokens)

	legacy, err := (&OpenAICompletionsConverter{}).FromProviderResponse(map[string]any{
		"model":   "legacy-model",
		"choices": []any{map[string]any{"text": "Completion result"}},
		"usage":   usage,
	}, "session")
	require.NoError(t, err)
	require.Len(t, legacy.Output, 1)
	assert.Equal(t, "legacy-model", legacy.Model)
	assert.Equal(t, "completed", legacy.Status)
	assert.Equal(t, "text", legacy.Output[0].Type)
	assert.Equal(t, "Completion result", legacy.Output[0].Content)
	assert.Equal(t, 11, legacy.Usage.TotalTokens)
}
