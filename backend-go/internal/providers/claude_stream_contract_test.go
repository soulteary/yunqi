package providers

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestClaudeNativeStreamRepairsMessageAndToolStartMetadata(t *testing.T) {
	const source = `data: {"type":"message_start","message":{"model":"fixture-model"}}

data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":"answer"}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":" continued"}}

data: {"type":"content_block_stop","index":0}

data: {"type":"content_block_start","index":3,"content_block":{"type":"tool_use","name":"inspect"}}

data: {"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"{}"}}

data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"input_tokens":11,"output_tokens":4}}

data: {"type":"message_stop"}

`
	events, err := collectClaudeContractStream(t, io.NopCloser(strings.NewReader(source)))
	if err != nil {
		t.Fatal(err)
	}
	assertClaudeMessageAndToolStart(t, events)
	assertClaudeStreamEventCounts(t, events, map[string]int{"message_start": 1, "content_block_start": 2, "message_delta": 1, "message_stop": 1})
}

func assertClaudeMessageAndToolStart(t *testing.T, frames []string) {
	t.Helper()
	var gotMessage, gotTool bool
	for _, frame := range frames {
		event := decodeClaudeContractEvent(t, frame)
		switch event["type"] {
		case "message_start":
			gotMessage = true
			message, _ := event["message"].(map[string]interface{})
			if id, _ := message["id"].(string); id == "" || message["type"] != "message" || message["role"] != "assistant" || message["content"] == nil {
				t.Errorf("normalized message start = %+v", message)
			}
		case "content_block_start":
			if event["index"] != float64(3) {
				continue
			}
			gotTool = true
			tool, _ := event["content_block"].(map[string]interface{})
			if id, _ := tool["id"].(string); id == "" || tool["type"] != "tool_use" || tool["name"] != "inspect" {
				t.Errorf("normalized tool start = %+v", tool)
			}
		}
	}
	if !gotMessage || !gotTool {
		t.Fatalf("normalized stream omitted a start event: %v", frames)
	}
}

func TestClaudeStreamSynthesizesSingleToolStartForUnframedDeltas(t *testing.T) {
	const source = `{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{"}}
{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"}"}}
{"usage":{"prompt_tokens":18,"completion_tokens":5}}`
	events, err := collectClaudeContractStream(t, io.NopCloser(strings.NewReader(source)))
	if err != nil {
		t.Fatal(err)
	}
	assertClaudeStreamEventCounts(t, events, map[string]int{
		"message_start": 1, "content_block_start": 1, "content_block_delta": 2,
		"content_block_stop": 1, "message_delta": 1, "message_stop": 1,
	})
	for _, frame := range events {
		if event := decodeClaudeContractEvent(t, frame); event["type"] == "message_delta" {
			usage, _ := event["usage"].(map[string]interface{})
			if usage["input_tokens"] != float64(18) || usage["output_tokens"] != float64(5) {
				t.Fatalf("usage from untyped provider frame was lost: %+v", event)
			}
		}
	}
}

func TestClaudeStreamWrapPreservesUnknownProviderData(t *testing.T) {
	const incoming = "data: not JSON\n\nevent: provider.extension\ndata: legacy payload\n\n"
	events, err := collectClaudeContractStream(t, io.NopCloser(strings.NewReader(incoming)))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(events, ""); got != incoming {
		t.Fatalf("non-JSON extension frames = %q, want %q", got, incoming)
	}
}

func TestClaudeStreamReadErrorsDistinguishEndedToolUse(t *testing.T) {
	t.Run("ordinary read failure", func(t *testing.T) {
		cause := errors.New("provider response interrupted")
		body := &claudeContractReadCloser{Reader: iotest.ErrReader(cause)}
		events, err := collectClaudeContractStream(t, body)
		if !errors.Is(err, cause) || len(events) != 0 || !body.closed {
			t.Fatalf("read failure = %v, events=%v, closed=%t", err, events, body.closed)
		}
	})
	t.Run("connection ends after tool completion", func(t *testing.T) {
		const events = `data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","name":"inspect","id":"tool_1"}}

data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":2}}

`
		body := &claudeContractReadCloser{Reader: io.MultiReader(strings.NewReader(events), iotest.ErrReader(io.ErrUnexpectedEOF))}
		got, err := collectClaudeContractStream(t, body)
		if err != nil || !body.closed {
			t.Fatalf("completed tool stream = %v, closed=%t", err, body.closed)
		}
		assertClaudeStreamEventCounts(t, got, map[string]int{"message_delta": 1, "message_stop": 1})
	})
}

type claudeContractReadCloser struct {
	io.Reader
	closed bool
}

func (b *claudeContractReadCloser) Close() error {
	b.closed = true
	return nil
}

func collectClaudeContractStream(t *testing.T, body io.ReadCloser) ([]string, error) {
	t.Helper()
	events, failures, err := (&ClaudeProvider{}).HandleStreamResponse(body)
	if err != nil {
		return nil, err
	}
	var result []string
	for frame := range events {
		result = append(result, frame)
	}
	return result, <-failures
}

func assertClaudeStreamEventCounts(t *testing.T, frames []string, want map[string]int) {
	t.Helper()
	counts := make(map[string]int)
	for _, frame := range frames {
		event := decodeClaudeContractEvent(t, frame)
		name, _ := event["type"].(string)
		counts[name]++
	}
	for typ, count := range want {
		if counts[typ] != count {
			t.Errorf("stream has %d %s events, want %d", counts[typ], typ, count)
		}
	}
}

func decodeClaudeContractEvent(t *testing.T, frame string) map[string]interface{} {
	t.Helper()
	_, payload, ok := strings.Cut(frame, "data: ")
	if !ok {
		t.Fatalf("missing SSE data: %q", frame)
	}
	var result map[string]interface{}
	if err := json.Unmarshal([]byte(payload), &result); err != nil {
		t.Fatalf("decode SSE event %q: %v", frame, err)
	}
	return result
}
