package converters

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/soulteary/yunqi/internal/session"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/tidwall/gjson"
)

func TestResponsesInputNormalizesChatImageRepresentations(t *testing.T) {
	raw := []byte(`{"input":[{"type":"message","content":[
		{"text":"Compare these"},
		{"type":"input_image","image_url":{"url":"https://example.test/map.png","detail":"low"},"detail":"high"},
		{"type":"input_image","source":{"type":"base64","media_type":"image/png","data":"YQ=="}},
		{"type":"input_image","image_url":"","source":{"type":"url","url":"https://example.test/chart.png"},"detail":"low"},
		{"type":"input_image","image_url":{}},
		{"type":"input_image","source":{"type":"url"}},
		{"type":"input_image","source":{"type":"base64","media_type":"image/png"}},
		null
	]}]}`)
	var req types.ResponsesRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}
	result, err := (&OpenAIChatConverter{}).ToProviderRequest(&session.Session{}, &req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	msg := gjson.GetBytes(body, "messages.0")
	want := `[{"text":"Compare these","type":"text"},{"image_url":{"detail":"high","url":"https://example.test/map.png"},"type":"image_url"},{"image_url":{"url":"data:image/png;base64,YQ=="},"type":"image_url"},{"image_url":{"detail":"low","url":"https://example.test/chart.png"},"type":"image_url"}]`
	assert.Equal(t, "user", msg.Get("role").String())
	assert.JSONEq(t, want, msg.Get("content").Raw)

	items := req.Input.([]any)
	content := items[0].(map[string]any)["content"].([]any)
	firstImage := content[1].(map[string]any)["image_url"].(map[string]any)
	if firstImage["detail"] != "low" {
		t.Errorf("source detail changed to %v", firstImage["detail"])
	}
}

func TestTypedResponsesInputReplaysNestedToolResults(t *testing.T) {
	items := []types.ResponsesItem{
		{
			Type: "function_call",
			Content: map[string]any{"content": map[string]any{
				"call_id": "lookup", "name": "catalog", "arguments": `{"title":"Example"}`,
			}},
		},
		{
			Type: "function_call_output",
			Content: map[string]any{"content": map[string]any{
				"name": "lookup", "output": map[string]any{"result": "available"},
			}},
		},
		{
			Type: "function_call",
			Content: map[string]any{"call_id": "inventory", "name": "catalog",
				"arguments": `{"title":"Second"}`,
			},
		},
		{
			Type: "function_call_output",
			Content: map[string]any{"call_id": "inventory",
				"output": "in stock",
			},
		},
	}
	body, err := (&OpenAIChatConverter{}).ToProviderRequest(&session.Session{}, &types.ResponsesRequest{Input: items})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	messages := gjson.GetBytes(raw, "messages").Array()
	if len(messages) != 4 {
		t.Fatalf("messages = %s, want two call/result pairs", raw)
	}
	for i, expected := range []struct{ id, arguments, output string }{
		{"lookup", `{"title":"Example"}`, `{"result":"available"}`},
		{"inventory", `{"title":"Second"}`, "in stock"},
	} {
		call, output := messages[i*2].Get("tool_calls.0"), messages[i*2+1]
		if call.Get("id").String() != expected.id || call.Get("function.name").String() != "catalog" ||
			call.Get("function.arguments").String() != expected.arguments {
			t.Errorf("call %d = %s", i, call.Raw)
		}
		if output.Get("role").String() != "tool" || output.Get("tool_call_id").String() != expected.id ||
			output.Get("content").String() != expected.output {
			t.Errorf("result %d = %s", i, output.Raw)
		}
	}
}

func TestChatToolMediaMapsToResponsesOutputParts(t *testing.T) {
	raw := []byte(`{"messages":[
		{"role":"assistant","tool_calls":[{"id":"documents","type":"function","function":{"name":"get_documents","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"documents","content":[
			{"type":"text","text":"Two documents"},
			{"type":"image_url","image_url":{"url":"data:image/png;base64,YQ==","detail":"high"}},
			{"type":"file","file":{"filename":"list.pdf","file_data":"data:application/pdf;base64,Yg=="}},
			"unsupported scalar"
		]}
	]}`)
	converted := ConvertChatRequestToResponsesRequest(raw)
	item := gjson.GetBytes(converted, "input.1")
	if item.Get("type").String() != "function_call_output" || item.Get("call_id").String() != "documents" {
		t.Fatalf("converted tool result = %s", item.Raw)
	}
	want := `[{"text":"Two documents","type":"input_text"},{"detail":"high","image_url":"data:image/png;base64,YQ==","type":"input_image"},{"file_data":"data:application/pdf;base64,Yg==","filename":"list.pdf","type":"input_file"}]`
	assert.JSONEq(t, want, item.Get("output").Raw)
}

func TestClaudeToolOutputPreservesPortableMediaAndScalars(t *testing.T) {
	input := []any{
		"retrieved document",
		map[string]any{"type": "input_image", "image_url": "https://example.test/figure.png"},
		map[string]any{"type": "file", "file": map[string]any{"file_data": "Yg=="}},
	}
	want := []any{
		"retrieved document",
		map[string]any{"type": "image", "source": map[string]any{"type": "url", "url": "https://example.test/figure.png"}},
		map[string]any{"type": "document", "source": map[string]any{"type": "base64", "media_type": "application/pdf", "data": "Yg=="}},
	}
	output, err := ConvertToolOutputToClaude(input)
	if err != nil || !reflect.DeepEqual(output, want) {
		t.Fatalf("output = %#v, error = %v, want %#v", output, err, want)
	}

	malformed := []any{map[string]any{"type": "input_image", "image_url": ""}}
	if output, err := ConvertToolOutputToClaude(malformed); err == nil || output != nil {
		t.Errorf("invalid image produced %#v, error = %v", output, err)
	}
}

func TestChatReplayPreservesTypedResponsesReasoningSummaries(t *testing.T) {
	history := &session.Session{Messages: []types.ResponsesItem{
		{Type: "reasoning", Summary: []types.ContentBlock{{Type: "summary_text", Text: "Find relevant books"}, {Type: "summary_text"}, {Type: "summary_text", Text: "Sort by date"}}},
		{Type: "reasoning", Content: []map[string]any{{"text": "Use the newest edition"}, {"text": ""}}},
		{Type: "message", Role: "assistant", Content: "Here is the result"},
	}}
	messages, err := ResponsesToOpenAIChatMessages(history, "Which edition?", "")
	if err != nil || len(messages) != 2 {
		t.Fatalf("messages = %#v, error = %v", messages, err)
	}
	assistant := messages[0]
	assert.Equal(t, "assistant", assistant["role"])
	assert.Equal(t, "Here is the result", assistant["content"])
	assert.Equal(t, "Find relevant books\nSort by date\nUse the newest edition", assistant["reasoning_content"])
	assert.Equal(t, map[string]any{"role": "user", "content": "Which edition?"}, messages[1])
}
