package utils

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestFormatJSONForLogSummarizesStructuredContentAndTools(t *testing.T) {
	longText := strings.Repeat("fixture text ", 20)
	shortText := longText[:200] + "..."
	ciphertext := strings.Repeat("encoding", 20)
	input := map[string]any{
		"content": []any{
			map[string]any{"type": "output_text", "text": longText},
			map[string]any{"type": "tool_use", "id": "use-id", "name": "lookup", "input": map[string]any{"text": longText}},
			map[string]any{"type": "tool_result", "tool_use_id": "use-id", "content": longText, "is_error": true},
			map[string]any{"type": "image", "source": map[string]any{"type": "base64", "data": "fixture-bytes"}},
			map[string]any{"type": "reasoning", "summary": "synthetic summary", "encrypted_content": ciphertext},
			map[string]any{"type": "function_call", "call_id": "call-id", "name": "lookup", "arguments": longText},
			map[string]any{"type": "function_call_output", "call_id": "call-id", "output": longText},
			"unknown content entry",
		},
		"tools": []any{
			map[string]any{"name": "search", "input_schema": map[string]any{"type": "object"}},
			map[string]any{"type": "function", "function": map[string]any{"name": "lookup", "description": longText}},
		},
	}
	want := map[string]any{
		"content": []any{
			map[string]any{"type": "output_text", "text": shortText},
			map[string]any{"type": "tool_use", "id": "use-id", "name": "lookup", "input": map[string]any{"text": shortText}},
			map[string]any{"type": "tool_result", "tool_use_id": "use-id", "content": shortText, "is_error": true},
			map[string]any{"type": "image", "source": map[string]any{"type": "base64"}},
			map[string]any{"type": "reasoning", "summary": "synthetic summary", "encrypted_content": ciphertext[:100] + "..."},
			map[string]any{"type": "function_call", "call_id": "call-id", "name": "lookup", "arguments": shortText},
			map[string]any{"type": "function_call_output", "call_id": "call-id", "output": shortText},
			"unknown content entry",
		},
		"tools": []any{"search", "lookup"},
	}
	assertJSONLogStructure(t, FormatJSONForLog(input, 0), want)
}

func TestFormatJSONForLogSummarizesGeminiParts(t *testing.T) {
	longText := strings.Repeat("diagnostic", 30)
	shortText := longText[:200] + "..."
	data := strings.Repeat("dGVzdA", 20)
	file := map[string]any{"mimeType": "application/pdf", "fileUri": "https://fixture.example.com/file"}
	input := map[string]any{
		"contents": []any{map[string]any{"role": "model", "parts": []any{
			map[string]any{"text": longText, "thought": true},
			map[string]any{"functionCall": map[string]any{"name": "lookup", "args": []any{longText, true}}},
			map[string]any{"functionResponse": map[string]any{"name": "lookup", "response": map[string]any{"text": longText}}},
			map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": data}},
			map[string]any{"fileData": file},
			"unexpected part",
		}}},
		"tools": []any{map[string]any{"functionDeclarations": []any{map[string]any{"name": "lookup", "description": longText}}}},
	}
	want := map[string]any{
		"contents": []any{map[string]any{"role": "model", "parts": []any{
			map[string]any{"text": shortText, "thought": true},
			map[string]any{"functionCall": map[string]any{"name": "lookup", "args": []any{shortText, true}}},
			map[string]any{"functionResponse": map[string]any{"name": "lookup", "response": map[string]any{"text": shortText}}},
			map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": data[:50] + "...[base64]"}},
			map[string]any{"fileData": file},
			"unexpected part",
		}}},
		"tools": []any{"lookup"},
	}
	assertJSONLogStructure(t, FormatJSONForLog(input, 0), want)
}

func TestFormatJSONBytesForLogPreservesOrdinaryValuesAndPlainText(t *testing.T) {
	const mixed = `{"entries":["text",4,false,true,null,[],{}]}`
	assertJSONLogStructure(t, FormatJSONBytesForLog([]byte(mixed), 0), map[string]any{
		"entries": []any{"text", float64(4), false, true, nil, []any{}, map[string]any{}},
	})
	const plain = "plain diagnostic output"
	if got := FormatJSONBytesForLog([]byte(plain), 10); got != plain {
		t.Errorf("plain diagnostic output = %q, want %q", got, plain)
	}
}

func assertJSONLogStructure(t *testing.T, raw string, want map[string]any) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("diagnostic summary is invalid JSON: %v\n%s", err, raw)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("diagnostic summary = %+v, want %+v", got, want)
	}
}
