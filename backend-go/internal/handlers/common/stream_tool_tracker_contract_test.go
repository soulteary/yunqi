package common

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestResponsesStreamToolTrackerKeepsInterleavedCallsIndependent(t *testing.T) {
	tracker := NewStreamToolCallTracker()
	for _, tc := range []struct {
		event   string
		pending bool
	}{
		{`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"message"}}`, false},
		{`data: {"type":"response.output_item.added","output_index":2,"item":{"type":"function_call","name":"Read","arguments":{"file_path":"notes.md"}}}`, true},
		{`data: {"type":"response.function_call_arguments.delta","output_index":3,"delta":"{\"query\":"}`, true},
		{`data: {"type":"response.function_call_arguments.delta","output_index":3,"delta":"\"books\"}"}`, true},
		{`data: {"type":"response.function_call_arguments.done","output_index":3,"arguments":{"query":"books"},"item":{"name":"lookup"}}`, true},
		{`data: {"type":"response.output_item.done","output_index":2,"item":{"type":"function_call","name":"Read"}}`, true},
		{`data: {"type":"response.output_item.done","output_index":3,"item":{"type":"function_call"}}`, false},
	} {
		malformed, name := tracker.ProcessResponsesEvent(tc.event)
		assert.False(t, malformed, tc.event)
		assert.Empty(t, name, tc.event)
		assert.Equal(t, tc.pending, tracker.HasPendingToolCall(), tc.event)
	}
}

func TestResponsesStreamToolTrackerReportsMalformedCompletedItems(t *testing.T) {
	for _, tc := range []struct {
		name string
		item string
		want string
	}{
		{"missing custom input", `{"type":"custom_tool_call"}`, "tool_2"},
		{"blank custom input", `{"type":"custom_tool_call","name":"annotate","input":"   "}`, "annotate"},
		{"empty custom object", `{"type":"custom_tool_call","name":"annotate","input":{}}`, "annotate"},
		{"empty custom array", `{"type":"custom_tool_call","name":"annotate","input":[]}`, "annotate"},
		{"custom text", `{"type":"custom_tool_call","name":"annotate","input":"Library notes"}`, ""},
		{"custom scalar", `{"type":"custom_tool_call","name":"annotate","input":4}`, ""},
		{"empty required function arguments", `{"type":"function_call","name":"Read","arguments":"{}"}`, "Read"},
		{"argument-free function", `{"type":"function_call","name":"clock","arguments":"{}"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tracker := NewStreamToolCallTracker()
			event := `data: {"type":"response.completed","response":{"output":[{"type":"message"},null,` + tc.item + `]}}`
			malformed, name := tracker.ProcessResponsesEvent(event)
			assert.Equal(t, tc.want != "", malformed)
			assert.Equal(t, tc.want, name)
			assert.False(t, tracker.HasPendingToolCall())
		})
	}
}

func TestResponsesStreamToolTrackerPrefersAuthoritativeCompletedArguments(t *testing.T) {
	tracker := NewStreamToolCallTracker()
	tracker.ProcessResponsesEvent("event: response.function_call_arguments.done\ndata: ignored\ndata: " +
		`{"type":"response.function_call_arguments.done","output_index":4,"arguments":{"file_path":"notes.md"},"item":{"name":"Read"}}`)
	malformed, name := tracker.ProcessResponsesEvent(`data: {"type":"response.output_item.done","output_index":4,"item":{"type":"function_call","args":"{"}}`)
	assert.True(t, malformed)
	assert.Equal(t, "Read", name)
	assert.False(t, tracker.HasPendingToolCall())

	malformed, name = tracker.ProcessResponsesEvent(`data: {"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","arguments":"{"}}`)
	assert.True(t, malformed)
	assert.Equal(t, "tool_1", name)
}

func TestClaudePreflightObservesToolCompletionWithoutText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const firstEvent = `data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","name":"Read","input":{"file_path":"notes.md"}}}`
		const lastEvent = `data: {"type":"content_block_stop","index":0}`
		events := make(chan string, 2)
		observer := &StreamTimeoutObserver{startedAt: time.Now()}
		go func() {
			defer close(events)
			for _, event := range []string{firstEvent, lastEvent} {
				time.Sleep(2 * time.Millisecond)
				events <- event
			}
		}()
		result := PreflightStreamEvents(events, nil, StreamPreflightTimeouts{FirstContentTimeoutMs: 10}, observer)
		assert.False(t, result.IsEmpty)
		assert.NoError(t, result.Error)
		assert.Equal(t, []string{firstEvent, lastEvent}, result.BufferedEvents)
		assert.True(t, observer.HasFirstContent())
		assert.EqualValues(t, 4, observer.FirstContentMs())
	})
}

func TestClaudePreflightTimesOutBeforeIncompleteToolCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const start = `data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","name":"Read","input":{}}}`
		events := make(chan string, 1)
		events <- start
		observer := &StreamTimeoutObserver{startedAt: time.Now()}

		result := PreflightStreamEvents(events, nil, StreamPreflightTimeouts{FirstContentTimeoutMs: 10}, observer)
		assert.True(t, result.HasError)
		assert.ErrorIs(t, result.Error, ErrStreamFirstContentTimeout)
		assert.Equal(t, []string{start}, result.BufferedEvents)
		assert.False(t, observer.HasFirstContent())
	})
}
