package converters

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestClaudeResponsesStreamRecoversMissingStartsAndPreservesFinalUsage(t *testing.T) {
	var state any
	convert := func(line string) []string {
		return ConvertClaudeMessagesToResponses(t.Context(), "fixture-model", []byte(`{"instructions":"Keep the final summary."}`), nil, []byte(line), &state)
	}
	for _, line := range []string{"event: ping", "data: [DONE]", `data: {"ignored":true}`} {
		require.Empty(t, convert(line))
	}
	var events []string
	for _, line := range []string{
		`data: {"type":"message_start","message":{"usage":{"input_tokens":5,"cache_read_input_tokens":3,"cache_creation_input_tokens":2,"cache_creation_5m_input_tokens":1,"cache_creation_1h_input_tokens":1}}}`,
		`data: {"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"Consider the notes."}}`,
		`data: {"type":"content_block_stop"}`,
		`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"Summary ready."}}`,
		`data: {"type":"message_delta","usage":{"input_tokens":7,"output_tokens":4,"cache_read_input_tokens":8,"cache_creation_input_tokens":9,"cache_creation_5m_input_tokens":3,"cache_creation_1h_input_tokens":6}}`,
		`data: {"type":"message_stop"}`,
	} {
		events = append(events, convert(line)...)
	}
	assertRecoveredClaudeStream(t, events)
}

func assertRecoveredClaudeStream(t *testing.T, events []string) {
	t.Helper()
	require.GreaterOrEqual(t, len(events), 4)
	created := claudeFixtureEventData(t, events[0])
	completed := claudeFixtureEventData(t, events[len(events)-1])
	require.Equal(t, "response.created", created.Get("type").String())
	require.Equal(t, "response.completed", completed.Get("type").String())
	require.True(t, strings.HasPrefix(created.Get("response.id").String(), "resp_"))
	require.Equal(t, created.Get("response.id").String(), completed.Get("response.id").String())
	require.Equal(t, "fixture-model", completed.Get("response.model").String())
	require.Equal(t, "Keep the final summary.", completed.Get("response.instructions").String())
	require.JSONEq(t, `{"input_tokens":7,"output_tokens":4,"total_tokens":11,"cache_read_input_tokens":8,"cache_creation_input_tokens":9,"cache_creation_5m_input_tokens":3,"cache_creation_1h_input_tokens":6}`, completed.Get("response.usage").Raw)
	require.Contains(t, completed.Get("response.output").Raw, "Consider the notes.")
	require.Contains(t, completed.Get("response.output").Raw, "Summary ready.")
}

func TestClaudeResponsesStreamCompletesHostedSearchWithOriginalQueryAndPublicError(t *testing.T) {
	var state any
	var events []string
	for _, line := range []string{
		`data: {"type":"message_start","message":{"id":"fixture-response"}}`,
		`data: {"type":"content_block_start","content_block":{"type":"server_tool_use","name":"web_search","id":"fixture-search","input":{"query":"fixture query"}}}`,
		`data: {"type":"content_block_start","content_block":{"type":"web_search_tool_result","tool_use_id":"fixture-search","content":{"type":"web_search_tool_result_error","error_code":"provider_private_reason","error_message":"private fixture"}}}`,
		`data: {"type":"message_stop"}`,
	} {
		events = append(events, ConvertClaudeMessagesToResponses(t.Context(), "fixture-model", nil, nil, []byte(line), &state)...)
	}
	require.NotEmpty(t, events)
	completed := claudeFixtureEventData(t, events[len(events)-1])
	item := completed.Get("response.output.0")
	require.Equal(t, "web_search_call", item.Get("type").String())
	require.Equal(t, "fixture-search", item.Get("id").String())
	require.Equal(t, "fixture query", item.Get("action.query").String())
	require.Equal(t, "failed", item.Get("status").String())
	require.Equal(t, "hosted_search_error", item.Get("error.code").String())
	require.NotContains(t, strings.Join(events, ""), "private fixture")
	require.NotContains(t, strings.Join(events, ""), "provider_private_reason")
}

func claudeFixtureEventData(t *testing.T, event string) gjson.Result {
	t.Helper()
	_, data, found := strings.Cut(event, "\ndata: ")
	require.True(t, found, "event: %q", event)
	require.True(t, gjson.Valid(strings.TrimSpace(data)))
	return gjson.Parse(data)
}
