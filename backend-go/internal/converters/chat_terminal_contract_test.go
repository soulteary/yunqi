package converters

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestChatConvertedResponsesEchoRequestSettings(t *testing.T) {
	original := []byte(`{
		"model":"chat-model","instructions":"Find a book","max_output_tokens":48,
		"parallel_tool_calls":false,"previous_response_id":"resp_prior",
		"reasoning":{"effort":"low"},"temperature":0.25,"top_p":0.8,
		"tool_choice":{"type":"function","name":"lookup"},
		"tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}],
		"metadata":{"source":"library"}
	}`)
	ctx := context.Background()
	streamed := chatCompletedResponse(t, original, []string{
		`data: {"id":"chat_result","choices":[{"delta":{"content":"Result"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	nonstream := ConvertOpenAIChatToResponsesNonStream(ctx, "", original, nil, []byte(`{"id":"chat_result","choices":[{"message":{"content":"Result"}}]}`), nil)

	for _, response := range []gjson.Result{streamed, gjson.Parse(nonstream)} {
		assert.Equal(t, "chat_result", response.Get("id").String())
		for _, field := range []string{"model", "instructions", "max_output_tokens", "parallel_tool_calls", "previous_response_id", "reasoning", "temperature", "top_p", "tool_choice", "tools", "metadata"} {
			want := gjson.GetBytes(original, field)
			got := response.Get(field)
			assert.True(t, got.Exists(), "%s is absent", field)
			assert.Equal(t, want.Value(), got.Value(), "%s", field)
		}
		assert.Equal(t, "Result", response.Get("output.0.content.0.text").String())
	}
}

func TestChatConvertedResponsesNormalizeProviderUsageAcrossModes(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want map[string]any
	}{
		{
			name: "Gemini prompt includes cache reads",
			raw:  `{"promptTokenCount":11,"cachedContentTokenCount":4,"candidatesTokenCount":3}`,
			want: map[string]any{"input_tokens": 7, "output_tokens": 3, "input_tokens_details.cached_tokens": 4, "total_tokens": 14},
		},
		{
			name: "Gemini input stays nonnegative",
			raw:  `{"promptTokenCount":2,"cachedContentTokenCount":4,"candidatesTokenCount":1}`,
			want: map[string]any{"input_tokens": 0, "output_tokens": 1, "input_tokens_details.cached_tokens": 4, "total_tokens": 5},
		},
		{
			name: "Claude five-minute cache",
			raw:  `{"input_tokens":7,"output_tokens":3,"cache_read_input_tokens":2,"cache_creation_5m_input_tokens":4}`,
			want: map[string]any{"input_tokens": 7, "output_tokens": 3, "cache_read_input_tokens": 2, "cache_creation_5m_input_tokens": 4, "cache_ttl": "5m", "total_tokens": 16},
		},
		{
			name: "Claude one-hour cache",
			raw:  `{"input_tokens":7,"output_tokens":3,"cache_creation_1h_input_tokens":4}`,
			want: map[string]any{"input_tokens": 7, "output_tokens": 3, "cache_creation_1h_input_tokens": 4, "cache_ttl": "1h", "total_tokens": 14},
		},
		{
			name: "OpenAI derives input after cache accounting",
			raw:  `{"prompt_tokens":3,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":5},"completion_tokens_details":{"reasoning_tokens":1}}`,
			want: map[string]any{"input_tokens": 0, "output_tokens": 2, "input_tokens_details.cached_tokens": 5, "output_tokens_details.reasoning_tokens": 1, "total_tokens": 7},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			streamed := chatCompletedResponse(t, nil, []string{
				`data: {"id":"chat_result","choices":[{"delta":{"content":"Result"}}]}`,
				fmt.Sprintf(`data: {"choices":[],"usage":%s}`, tc.raw),
			})
			body := fmt.Sprintf(`{"id":"chat_result","choices":[{"message":{"content":"Result"}}],"usage":%s}`, tc.raw)
			nonstream := ConvertOpenAIChatToResponsesNonStream(context.Background(), "", nil, nil, []byte(body), nil)
			for _, response := range []gjson.Result{streamed, gjson.Parse(nonstream)} {
				for key, expected := range tc.want {
					got := response.Get("usage." + key)
					assert.True(t, got.Exists(), "usage.%s is absent", key)
					assert.EqualValues(t, expected, got.Value(), "usage.%s", key)
				}
			}
		})
	}
}

func TestChatStreamClosesPendingTextAndRetainsSplitMarker(t *testing.T) {
	response := chatCompletedResponse(t, nil, []string{
		": keep-alive",
		`data: {"choices":[{"delta":{"content":"Plain response <thi"}}]}`,
	})
	assert.True(t, strings.HasPrefix(response.Get("id").String(), "resp_"))
	assert.Positive(t, response.Get("created_at").Int())
	assert.Equal(t, "completed", response.Get("status").String())
	assert.Equal(t, "Plain response <thi", response.Get("output.0.content.0.text").String())
}

func chatCompletedResponse(t *testing.T, original []byte, chunks []string) gjson.Result {
	t.Helper()
	ctx := context.Background()
	var state any
	for _, chunk := range chunks {
		ConvertOpenAIChatToResponses(ctx, "", original, nil, []byte(chunk), &state)
	}
	events := ConvertOpenAIChatToResponses(ctx, "", original, nil, []byte("data: [DONE]"), &state)
	require.NotEmpty(t, events)
	last := events[len(events)-1]
	_, data, ok := strings.Cut(last, "\ndata: ")
	require.True(t, ok, "missing event data: %q", last)
	require.Equal(t, "response.completed", gjson.Get(data, "type").String())
	return gjson.Get(data, "response")
}
