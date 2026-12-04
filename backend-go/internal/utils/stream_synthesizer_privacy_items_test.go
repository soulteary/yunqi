package utils

import (
	"strings"
	"testing"
)

func TestResponsesSynthesisKeepsTextWhileOmittingOpaqueItems(t *testing.T) {
	stream := NewStreamSynthesizer("responses")
	for _, event := range []string{
		`data: {"type":"response.output_item.added","output_index":4,"item":{"type":"future_text_item","content":[{"text":"First fragment"}]}}`,
		`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","summary":[{"text":"first thought"},{"part":{"text":"second thought"}}]}}`,
		`data: {"type":"response.output_item.done","output_index":1,"item":{"type":"reasoning","encrypted_content":"private reasoning bytes"}}`,
		`data: {"type":"response.output_item.done","output_index":2,"item":{"type":"compaction_summary","encrypted_content":"private compaction bytes"}}`,
		`data: {"type":"response.output_item.done","output_index":4,"item":{"type":"future_text_item","part":{"text":"Final public fragment"}}}`,
	} {
		stream.ProcessLine(event)
	}
	got := stream.GetSynthesizedContent()
	for _, want := range []string{"first thought\nsecond thought", "[encrypted_content omitted]", "Compaction: encrypted_content omitted", "Final public fragment"} {
		if !strings.Contains(got, want) {
			t.Errorf("result lacks %q: %q", want, got)
		}
	}
	for _, hidden := range []string{"private reasoning bytes", "private compaction bytes", "First fragment"} {
		if strings.Contains(got, hidden) {
			t.Errorf("result retained %q: %q", hidden, got)
		}
	}
}
