package providers

import (
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestResponsesStreamChangesBlockTypesAndReportsIncompleteUsage(t *testing.T) {
	const native = `event: response.completed
data: malformed JSON

data: {"type":"response.created","response":{"model":"fixture-model"}}

data: {"type":"response.output_text.delta","delta":"First portion"}

event: response.reasoning_summary_text.delta
data: {"text":"Summary reasoning"}

data: {"type":"response.output_text.delta","delta":"Last portion"}

event: response.incomplete
data: {"response":{"status":"incomplete","usage":{"input_tokens":20,"output_tokens":5,"cache_read_input_tokens":4,"cache_creation_input_tokens":5,"cache_creation_5m_input_tokens":2,"cache_creation_1h_input_tokens":3,"cache_ttl":"mixed"}}}

`
	events, failures, err := (&ResponsesProvider{}).HandleStreamResponse(io.NopCloser(strings.NewReader(native)))
	if err != nil {
		t.Fatal(err)
	}
	frames := collectStreamEvents(events)
	select {
	case upstreamErr := <-failures:
		if upstreamErr != nil {
			t.Fatalf("stream conversion returned %v", upstreamErr)
		}
	default:
	}
	assertResponsesIncompleteBlockOrder(t, frames)
	usage := extractMessageDeltaUsage(t, frames)
	if usage["input_tokens"] != float64(20) || usage["output_tokens"] != float64(5) || usage["cache_read_input_tokens"] != float64(4) ||
		usage["cache_creation_input_tokens"] != float64(5) || usage["cache_creation_5m_input_tokens"] != float64(2) ||
		usage["cache_creation_1h_input_tokens"] != float64(3) || usage["cache_ttl"] != "mixed" {
		t.Fatalf("incomplete stream usage = %+v", usage)
	}
}

func assertResponsesIncompleteBlockOrder(t *testing.T, frames []string) {
	t.Helper()
	var starts []string
	var stops []int
	var text []string
	var reason string
	for _, frame := range frames {
		_, payload, ok := strings.Cut(frame, "data: ")
		var event struct {
			Type         string `json:"type"`
			Index        int    `json:"index"`
			ContentBlock struct {
				Type string `json:"type"`
			} `json:"content_block"`
			Delta struct {
				Text       string `json:"text"`
				Thinking   string `json:"thinking"`
				StopReason string `json:"stop_reason"`
			} `json:"delta"`
		}
		if !ok {
			t.Fatalf("not an SSE data frame: %q", frame)
		}
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			t.Fatalf("decode frame %q: %v", frame, err)
		}
		switch event.Type {
		case "content_block_start":
			starts = append(starts, event.ContentBlock.Type)
		case "content_block_stop":
			stops = append(stops, event.Index)
		case "content_block_delta":
			text = append(text, event.Delta.Text+event.Delta.Thinking)
		case "message_delta":
			reason = event.Delta.StopReason
		}
	}
	if !slices.Equal(starts, []string{"text", "thinking", "text"}) || !slices.Equal(stops, []int{0, 1, 2}) {
		t.Fatalf("block framing = starts %v, stops %v", starts, stops)
	}
	if !slices.Equal(text, []string{"First portion", "Summary reasoning", "Last portion"}) || reason != "max_tokens" {
		t.Fatalf("incomplete contents = %v, stop reason = %q", text, reason)
	}
}
