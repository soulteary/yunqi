package providers

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/session"
	"github.com/soulteary/yunqi/internal/types"
)

func TestNativeResponsesFlattensCompatibleToolsAndPairsHistoricalCalls(t *testing.T) {
	const body = `{
		"model":"fixture-model",
		"tool_choice":{"type":"custom","name":"format_note"},
		"tools":[
			{"type":"function","name":"count_words","strict":true,"parameters":{"type":"object","additionalProperties":false}},
			{"type":"custom","name":"format_note","description":"Format a note.","format":{"type":"text"}},
			{"type":"namespace","name":"notes","tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}]}
		],
		"input":[
			{"type":"custom_tool_call","name":"format_note","call_id":"call_format","input":"sample note"},
			{"type":"custom_tool_call_output","call_id":"call_format","output":"formatted note"},
			{"type":"function_call","namespace":"notes","name":"lookup","call_id":"call_lookup","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_lookup","output":"example result"}
		]
	}`
	c := newFiberContext(http.MethodPost, "/v1/responses", []byte(body), t.Context())
	upstream := &config.UpstreamConfig{BaseURL: "https://fixture.example.invalid", ServiceType: "responses"}
	upstream.SetLearnedCompatTrait(config.TraitCodexNativeToolPassthrough, true)
	wire, _, err := (&ResponsesProvider{}).buildProviderRequestBody(c, "/v1/responses", []byte(body), upstream)
	if err != nil {
		t.Fatal(err)
	}
	data, ok := wire.(map[string]interface{})
	if !ok {
		t.Fatalf("native request = %T", wire)
	}
	names := assertNativeProviderToolDeclarations(t, data)
	assertNativeProviderToolHistory(t, data, names)
	if converted, _ := httpbridge.Value(c, "codex_native_tools_converted"); converted != true {
		t.Fatalf("request context omitted tool conversion marker: %v", converted)
	}
	if _, ok := httpbridge.Value(c, "codex_tool_context"); !ok {
		t.Fatal("request context omitted the tool mapping for response conversion")
	}
}

func assertNativeProviderToolDeclarations(t *testing.T, data map[string]interface{}) map[string]bool {
	t.Helper()
	tools, _ := data["tools"].([]interface{})
	if len(tools) != 3 {
		t.Fatalf("native tool list = %+v, want three declarations", tools)
	}
	names := make(map[string]bool, len(tools))
	for _, raw := range tools {
		tool, _ := raw.(map[string]interface{})
		name, _ := tool["name"].(string)
		if name == "" || tool["type"] != "function" || tool["function"] != nil {
			t.Fatalf("tool was not flattened for native Responses: %+v", tool)
		}
		if name == "count_words" {
			parameters, _ := tool["parameters"].(map[string]interface{})
			if tool["strict"] != true || parameters["additionalProperties"] != false {
				t.Errorf("original function schema changed: %+v", tool)
			}
		}
		names[name] = true
	}
	choice, _ := data["tool_choice"].(map[string]interface{})
	selected, _ := choice["name"].(string)
	if !names["count_words"] || !names[selected] || choice["type"] != "function" || choice["function"] != nil {
		t.Fatalf("native declarations or forced choice were lost: names=%v choice=%+v", names, choice)
	}
	return names
}

func assertNativeProviderToolHistory(t *testing.T, data map[string]interface{}, names map[string]bool) {
	t.Helper()
	input, _ := data["input"].([]interface{})
	if len(input) != 4 {
		t.Fatalf("a paired tool declaration or output was dropped: %+v", input)
	}
	for i, wantID := range []string{"call_format", "call_lookup"} {
		call, _ := input[2*i].(map[string]interface{})
		output, _ := input[2*i+1].(map[string]interface{})
		name, _ := call["name"].(string)
		if call["type"] != "function_call" || output["type"] != "function_call_output" || call["call_id"] != wantID ||
			output["call_id"] != wantID || !names[name] || call["input"] != nil || call["namespace"] != nil {
			t.Fatalf("paired tool history was altered: call=%+v, output=%+v", call, output)
		}
		if i == 0 {
			args, _ := call["arguments"].(string)
			if !strings.Contains(args, "sample note") {
				t.Errorf("custom call arguments = %q", args)
			}
		}
	}
}

func TestResponsesToOpenAIUsesStoredConversationBeforeCurrentInput(t *testing.T) {
	manager := session.NewSessionManager(time.Hour, 100, 10000)
	manager.CreateCompactedSession("resp_prior", []types.ResponsesItem{
		{Type: "message", Role: "user", Content: "Earlier question"},
		{Type: "message", Role: "assistant", Content: "Earlier answer"},
	}, 10)
	const body = `{"model":"fixture-model","input":"Follow-up question","previous_response_id":"resp_prior"}`
	provider := &ResponsesProvider{SessionManager: manager}
	c := newFiberContext(http.MethodPost, "/v1/responses", []byte(body), t.Context())
	wire, _, err := provider.buildProviderRequestBody(c, "/v1/responses", []byte(body), &config.UpstreamConfig{ServiceType: "openai"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	var chat struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &chat); err != nil {
		t.Fatalf("decode translated chat body: %v, raw=%s", err, raw)
	}
	if len(chat.Messages) != 3 || chat.Messages[0].Content != "Earlier question" ||
		chat.Messages[1].Role != "assistant" || chat.Messages[1].Content != "Earlier answer" ||
		chat.Messages[2].Content != "Follow-up question" {
		t.Fatalf("conversation was not replayed in order: %+v", chat.Messages)
	}
}
