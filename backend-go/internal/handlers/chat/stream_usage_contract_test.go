package chat

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestResponsesChatStreamPreservesUsageAndToolEvents(t *testing.T) {
	for _, tc := range []struct {
		name, completed, reason string
	}{
		{
			name:      "nested usage on completed response",
			completed: `{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":12,"output_tokens":4}}}`,
			reason:    "tool_calls",
		},
		{
			name:      "flat usage on compatible response",
			completed: `{"type":"response.completed","response":{"status":"incomplete"},"usage":{"input_tokens":12,"output_tokens":4}}`,
			reason:    "length",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(w)
			upstream := strings.Join([]string{
				`data: {"type":"response.output_text.delta","delta":"Checking"}`,
				`data: {"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_weather","name":"weather"}}`,
				`data: {"type":"response.function_call_arguments.delta","delta":"{\"city\":"}`,
				`data: {"type":"response.function_call_arguments.delta","delta":"\"Paris\"}"}`,
				`data: ` + tc.completed,
				"",
			}, "\n\n")
			usage, err := streamResponsesToChat(c, &http.Response{Body: io.NopCloser(strings.NewReader(upstream))},
				w, "fixture-model", nil, false, nil, common.StreamPreflightTimeouts{InactivityTimeoutMs: 1000},
				common.NewStreamProgressLogger("test", time.Now(), false))
			require.NoError(t, err)
			require.NotNil(t, usage)
			require.Equal(t, 12, usage.InputTokens)
			require.Equal(t, 4, usage.OutputTokens)

			chunks := decodeChatContractChunks(t, w.Body.String())
			require.Len(t, chunks, 6)
			require.Equal(t, "assistant", chunks[0].Choices[0].Delta.Role)
			require.Equal(t, "Checking", chunks[1].Choices[0].Delta.Content)
			for _, chunk := range chunks[2:5] {
				require.Len(t, chunk.Choices[0].Delta.ToolCalls, 1)
			}
			call := chunks[2].Choices[0].Delta.ToolCalls[0]
			require.Equal(t, "call_weather", call.ID)
			require.Equal(t, "weather", call.Function.Name)
			first := chunks[3].Choices[0].Delta.ToolCalls[0]
			second := chunks[4].Choices[0].Delta.ToolCalls[0]
			require.Equal(t, call.Index, first.Index)
			require.Equal(t, call.Index, second.Index)
			require.JSONEq(t, `{"city":"Paris"}`, first.Function.Arguments+second.Function.Arguments)
			require.Equal(t, tc.reason, chunks[5].Choices[0].FinishReason)
		})
	}
}

func TestClaudeChatStreamKeepsInputUsageFromMessageStart(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(w)
	prefix := []byte("data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":23}}}\n\ndata: ")
	upstream := strings.Join([]string{
		`{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"Think first"}}`,
		`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"Answer"}}`,
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":8}}`,
		"",
	}, "\n\n")
	usage, err := streamClaudeToChat(c, &http.Response{Body: io.NopCloser(strings.NewReader(upstream))},
		w, "fixture-model", nil, false, prefix, common.StreamPreflightTimeouts{InactivityTimeoutMs: 1000},
		common.NewStreamProgressLogger("test", time.Now(), false))
	require.NoError(t, err)
	require.NotNil(t, usage)
	require.Equal(t, 23, usage.InputTokens)
	require.Equal(t, 8, usage.OutputTokens)

	chunks := decodeChatContractChunks(t, w.Body.String())
	require.Len(t, chunks, 3)
	require.Equal(t, "Think first", chunks[0].Choices[0].Delta.ReasoningContent)
	require.Equal(t, "Answer", chunks[1].Choices[0].Delta.Content)
	require.Equal(t, "stop", chunks[2].Choices[0].FinishReason)
	require.Equal(t, 23, chunks[2].Usage.PromptTokens)
	require.Equal(t, 8, chunks[2].Usage.CompletionTokens)
	require.Equal(t, 31, chunks[2].Usage.TotalTokens)
}

type chatContractChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		FinishReason string `json:"finish_reason"`
		Delta        struct {
			Role, Content    string
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				ID       string
				Index    int
				Function struct{ Name, Arguments string }
			} `json:"tool_calls"`
		}
	}
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	}
}

func decodeChatContractChunks(t *testing.T, body string) []chatContractChunk {
	t.Helper()
	var result []chatContractChunk
	lines := strings.Split(strings.TrimSpace(body), "\n\n")
	require.Equal(t, 1, strings.Count(body, "data: [DONE]"))
	require.Equal(t, "data: [DONE]", lines[len(lines)-1])
	for _, line := range lines[:len(lines)-1] {
		data, ok := strings.CutPrefix(line, "data: ")
		require.True(t, ok, line)
		var chunk chatContractChunk
		require.NoError(t, json.Unmarshal([]byte(data), &chunk))
		require.Equal(t, "fixture-model", chunk.Model)
		require.Len(t, chunk.Choices, 1)
		result = append(result, chunk)
	}
	return result
}
