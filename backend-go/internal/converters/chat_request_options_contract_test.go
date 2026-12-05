package converters

import (
	"fmt"
	"testing"

	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesChatRequestNormalizesReasoningEffortAcrossProviders(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"off", "none"}, {"auto", "auto"}, {"minimal", "low"}, {"low", "low"},
		{"medium", "medium"}, {"high", "high"}, {"xhigh", "xhigh"}, {"vendor_custom", "auto"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			request := fmt.Sprintf(`{"input":"Write the summary.","reasoning":{"effort":%q},"user":"fixture-operator","temperature":0.2,"top_p":0.7,"max_output_tokens":32}`, tc.input)
			body := ConvertResponsesToOpenAIChatRequest("fixture-model", []byte(request), true)
			wire := gjson.ParseBytes(body)
			require.Equal(t, tc.want, wire.Get("reasoning_effort").String())
			require.Equal(t, "fixture-operator", wire.Get("user").String())
			require.EqualValues(t, 32, wire.Get("max_tokens").Int())
			require.Equal(t, 0.2, wire.Get("temperature").Float())
			require.Equal(t, 0.7, wire.Get("top_p").Float())
			require.Equal(t, "Write the summary.", wire.Get("messages.0.content").String())
			require.True(t, wire.Get("stream_options.include_usage").Bool())
		})
	}
}

func TestResponsesChatRequestKeepsToolSettingsOnlyWithProviderTools(t *testing.T) {
	for _, tc := range []struct {
		name, tools string
		want        bool
	}{
		{"no tools", "[]", false},
		{"normal function", `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := []byte(`{"input":"Read the note.","tools":` + tc.tools + `,"parallel_tool_calls":false,"tool_choice":{"type":"function","function":{"name":"lookup"}}}`)
			wire := gjson.ParseBytes(ConvertResponsesToOpenAIChatRequest("fixture-model", request, false))
			require.Equal(t, tc.want, wire.Get("parallel_tool_calls").Exists())
			require.Equal(t, tc.want, wire.Get("tool_choice").Exists())
			if tc.want {
				require.Equal(t, gjson.False, wire.Get("parallel_tool_calls").Type)
				require.Equal(t, "lookup", wire.Get("tool_choice.function.name").String())
			}
		})
	}
}

func TestChatToolHistoryPairsJSONAndTypedCallsWithoutCrossingCallIDs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		calls any
	}{
		{"JSON-decoded calls", []any{nil, map[string]any{"id": ""}, map[string]any{"id": "current"}}},
		{"typed calls", []types.OpenAIToolCall{{ID: ""}, {ID: "current"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			messages := []map[string]any{
				{"role": "assistant", "tool_calls": tc.calls},
				{"role": "tool", "tool_call_id": "unknown", "content": map[string]any{"result": "orphan"}},
				{"role": "user", "content": "Inspect the result."},
				{"role": "tool", "tool_call_id": "current", "content": "the current result"},
			}
			result := normalizeOpenAIToolCallMessages(messages)
			require.Len(t, result, 4)
			require.Equal(t, "current", result[1]["tool_call_id"])
			require.Equal(t, "the current result", result[1]["content"])
			require.Equal(t, "user", result[2]["role"])
			require.Equal(t, `Function call output (unknown): {"result":"orphan"}`, result[2]["content"])
			require.Equal(t, "Inspect the result.", result[3]["content"])
		})
	}
}
