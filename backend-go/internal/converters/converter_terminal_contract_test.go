package converters

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestSynthesizedResponsesTerminalClosesProviderContentBeforeFinalEvent(t *testing.T) {
	const claudeStart = `data: {"type":"message_start","message":{"id":"msg_fixture","model":"provider-model","usage":{"input_tokens":11}}}`
	for _, tc := range []struct {
		name, upstream, text, wantTerminal string
		lines                              []string
		convert                            func(context.Context, string, []byte, []byte, []byte, *any) []string
	}{
		{"Claude text", "claude", "buffered Claude text", "response.completed", []string{
			claudeStart,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"buffered Claude text"}}`,
		}, ConvertClaudeMessagesToResponses},
		{"Claude reasoning", "claude", "buffered Claude reasoning", "response.completed", []string{
			claudeStart,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"buffered Claude reasoning"}}`,
		}, ConvertClaudeMessagesToResponses},
		{"Claude tool", "claude", "fixture_tool", "response.completed", []string{
			claudeStart,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tool_1","name":"fixture_tool","input":{}}}`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}`,
		}, ConvertClaudeMessagesToResponses},
		{"Gemini text", "gemini", "buffered Gemini text", "response.completed", []string{
			`data: {"candidates":[{"content":{"parts":[{"text":"buffered Gemini text"}]}}]}`,
		}, ConvertGeminiStreamToResponses},
		{"Gemini reasoning", "gemini", "buffered Gemini reasoning", "response.failed", []string{
			`data: {"candidates":[{"content":{"parts":[{"text":"buffered Gemini reasoning","thought":true}]}}]}`,
		}, ConvertGeminiStreamToResponses},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := []byte(`{"model":"client-alias","input":"Summarize the state."}`)
			var state any
			var before []string
			for _, line := range tc.lines {
				before = append(before, tc.convert(t.Context(), "provider-model", request, nil, []byte(line), &state)...)
			}
			if len(before) == 0 {
				t.Fatal("provider fixture did not produce any open stream events")
			}
			after := SynthesizeResponsesCompleted(request, &state, tc.upstream, 0)
			assertSynthesizedResponsesTerminal(t, before, after, tc.text, tc.wantTerminal)
		})
	}
}

func assertSynthesizedResponsesTerminal(t *testing.T, before, after []string, expected, wantTerminal string) {
	t.Helper()
	sequence := decodedConverterFrame(t, before[len(before)-1]).Sequence
	var kinds []string
	for _, frame := range after {
		event := decodedConverterFrame(t, frame)
		if event.Sequence <= sequence {
			t.Fatalf("synthetic frame sequence = %d, want larger than %d", event.Sequence, sequence)
		}
		sequence = event.Sequence
		kinds = append(kinds, event.Type)
	}
	if !slices.Contains(kinds, "response.output_item.done") || len(kinds) == 0 || kinds[len(kinds)-1] != wantTerminal {
		t.Fatalf("open content did not close before %s: %v", wantTerminal, kinds)
	}
	if !strings.Contains(strings.Join(after, "\n"), expected) {
		t.Fatalf("synthesized terminal frames lost %q: %v", expected, after)
	}
}

func TestResponsesSyntheticTerminalCanStartWithoutConverterState(t *testing.T) {
	events := SynthesizeResponsesCompleted(nil, nil, "responses", 42)
	if len(events) != 1 {
		t.Fatalf("fallback emitted %d events, want one", len(events))
	}
	completed := decodedConverterFrame(t, events[0])
	if completed.Type != "response.completed" || completed.Sequence != 43 {
		t.Fatalf("fallback completion = %+v", completed)
	}
	incomplete := SynthesizeResponsesIncomplete(completed.Sequence+1, "", "fixture_interruption")
	parsed := decodedConverterFrame(t, incomplete)
	if parsed.Type != "response.incomplete" || parsed.Sequence != 44 || parsed.Response.ID == "" ||
		parsed.Response.Details.Reason != "fixture_interruption" {
		t.Fatalf("fallback incomplete response = %+v", parsed)
	}
}

type converterContractEvent struct {
	Type     string `json:"type"`
	Sequence int    `json:"sequence_number"`
	Response struct {
		ID      string `json:"id"`
		Details struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
	} `json:"response"`
}

func decodedConverterFrame(t *testing.T, frame string) converterContractEvent {
	t.Helper()
	_, data, ok := strings.Cut(frame, "data: ")
	if !ok {
		t.Fatalf("invalid SSE frame: %q", frame)
	}
	var event converterContractEvent
	if err := json.Unmarshal([]byte(data), &event); err != nil {
		t.Fatalf("parse SSE frame %q: %v", frame, err)
	}
	return event
}
