package utils

import (
	"strings"
	"testing"
)

func TestResponsesStreamSynthesisUsesFinalTextAndSummaryAcrossOutputIndexes(t *testing.T) {
	synthesizer := NewStreamSynthesizer("responses")
	events := []string{
		`data: {"type":"response.output_text.delta","output_index":2,"delta":"provisional answer"}`,
		`data: {"type":"response.content_part.done","output_index":2,"part":{"type":"output_text","text":"Final answer"}}`,
		`data: {"type":"response.audio_transcript.delta","output_index":1,"transcript":"Transcript first"}`,
		`data: {"type":"response.audio.delta","output_index":1,"delta":"fixture-audio-payload"}`,
		`data: {"type":"response.reasoning_summary_part.added","output_index":0,"part":{"type":"summary_text","text":"provisional summary"}}`,
		`data: {"type":"response.reasoning_summary_part.done","output_index":0,"part":{"type":"summary_text","text":"Final summary"}}`,
		`data: {"type":"response.reasoning_summary_text.done","output_index":1,"text":"Next summary"}`,
		`data: {"type":"response.output_json.done","output_index":3,"text":"{\"done\":true}"}`,
	}
	for _, line := range events {
		synthesizer.ProcessLine(line)
	}

	result := synthesizer.GetSynthesizedContent()
	for _, message := range []string{
		"[Audio delta omitted]", "Reasoning:\nFinal summary\nNext summary", "Transcript first\nFinal answer\n" + `{"done":true}`,
	} {
		if strings.Count(result, message) != 1 {
			t.Errorf("synthesized stream has %d occurrences of %q: %q", strings.Count(result, message), message, result)
		}
	}
	for _, discarded := range []string{"provisional answer", "provisional summary", "fixture-audio-payload"} {
		if strings.Contains(result, discarded) {
			t.Errorf("synthesized stream retained %q: %q", discarded, result)
		}
	}
}

func TestResponsesStreamSynthesisKeepsCompletedToolCallsAndProviderErrorsAfterRecovery(t *testing.T) {
	synthesizer := NewStreamSynthesizer("responses")
	synthesizer.ProcessLine(`data: {"type":`)
	if !synthesizer.IsParseFailed() {
		t.Fatal("truncated SSE data did not flag a parse failure")
	}
	for _, event := range []string{
		`data: {"type":"response.function_call_arguments.delta","output_index":2,"item_id":"tool-id","delta":"partial"}`,
		`data: {"type":"response.function_call_arguments.done","output_index":2,"item_id":"tool-id","arguments":"{\"query\":\"status\"}","item":{"name":"lookup"}}`,
		`data: {"type":"response.output_item.done","output_index":3,"item":{"type":"function_call_output","call_id":"tool-id","status":"complete"}}`,
		`data: {"type":"response.failed","response":{"error":{"code":"provider_error","message":"fixture provider offline"}}}`,
		`data: {"type":"error","error":{"code":"fixture_rate_limit"}}`,
		`data: {"type":"response.error","message":"fixture message"}`,
	} {
		synthesizer.ProcessLine(event)
	}
	if synthesizer.IsParseFailed() || !synthesizer.HasToolCalls() {
		t.Fatal("valid events after truncated data did not restore the synthesis state")
	}
	result := synthesizer.GetSynthesizedContent()
	for _, expected := range []string{
		`Tool Call: lookup({"query":"status"}) [ID: tool-id]`,
		"Tool Output: function_call_output(complete) [ID: tool-id]",
		"Error: fixture provider offline",
		"Error: fixture_rate_limit",
		"Error: fixture message",
	} {
		if !strings.Contains(result, expected) {
			t.Errorf("synthesized stream lacks %q: %q", expected, result)
		}
	}
}
