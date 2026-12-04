package converters

import (
	"encoding/json"
	"testing"
)

func TestNormalizeNonstandardChatRolesInDecodedRequest(t *testing.T) {
	var request map[string]any
	if err := json.Unmarshal([]byte(`{"messages":[
		{"role":"system","content":"instructions"},
		{"role":"user","content":"find a book"},
		{"role":"assistant","content":"searching"},
		{"role":"tool","tool_call_id":"search","content":"a result"},
		{"role":"developer","content":"additional context"},
		{"role":"function","tool_call_id":"lookup","content":"a second result"},
		{"content":"anonymous message"},
		"skip me"
	]}`), &request); err != nil {
		t.Fatal(err)
	}
	NormalizeNonstandardChatRolesInRequest(request)
	messages := request["messages"].([]any)
	want := []string{"system", "user", "assistant", "tool", "user", "tool", "user"}
	for i, role := range want {
		if got := messages[i].(map[string]any)["role"]; got != role {
			t.Errorf("messages[%d].role = %v, want %s", i, got, role)
		}
	}
	result := messages[5].(map[string]any)
	if result["tool_call_id"] != "lookup" || result["content"] != "a second result" {
		t.Errorf("tool response changed = %#v", result)
	}
	if messages[7] != "skip me" {
		t.Errorf("non-message entry changed = %#v", messages[7])
	}
}

func TestChatRoleRewritesInTypedRequest(t *testing.T) {
	messages := []map[string]any{
		{"role": "assistant", "content": "result"},
		{"role": "developer", "content": "context"},
		{"role": 42, "content": "unknown source"},
	}
	request := map[string]any{"messages": messages}
	if !RequestHasDeveloperRole(request) || !DowngradeDeveloperRoleToSystem(request) {
		t.Fatal("expected typed developer message to be detected and downgraded")
	}
	if RequestHasDeveloperRole(request) || DowngradeDeveloperRoleToSystem(request) {
		t.Fatal("expected developer rewrite to be idempotent")
	}
	if got := messages[1]; got["role"] != "system" || got["content"] != "context" {
		t.Errorf("downgraded developer message = %#v", got)
	}
	NormalizeNonstandardChatRolesInRequest(request)
	if messages[0]["role"] != "assistant" || messages[1]["role"] != "system" || messages[2]["role"] != "user" {
		t.Errorf("normalized messages = %#v", messages)
	}
}
