package chat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChatToClaudeRequestPreservesToolHistoryAndStructuredOutput(t *testing.T) {
	const input = `{
		"model":"client-alias","max_tokens":24,"max_completion_tokens":50,"temperature":0.2,"top_p":0.8,"user_id":"fixture-user",
		"response_format":{"type":"json_schema","json_schema":{"name":"result","strict":true,"schema":{"type":"object"}}},
		"messages":[
			{"role":"system","content":"first instruction"},
			{"role":"system","content":"second instruction"},
			null,
			{"role":"user","content":"Find the result"},
			{"role":"assistant","reasoning_content":"Check the tool","content":"Checking","tool_calls":[null,
				{"id":"call-one","function":{"name":"lookup","arguments":"{\"city\":\"Paris\"}"}},
				{"id":"call-two","function":{"name":"list","arguments":"unfinished"}}
			]},
			{"role":"tool","tool_call_id":"call-one","content":[{"type":"output_text","text":"Result"}]},
			{"role":"assistant","reasoning_content":"Finish the response","content":"Done"}
		],
		"tools":[null,{"type":"unsupported"},{"type":"function","function":{"name":"list"}},
			{"type":"function","function":{"name":"lookup","description":"Look up a city","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]
	}`
	got, err := convertChatToClaudeRequest([]byte(input), "resolved-claude-model", true)
	require.NoError(t, err)
	gotJSON, err := json.Marshal(got)
	require.NoError(t, err)
	require.JSONEq(t, `{
		"model":"resolved-claude-model","stream":true,"max_tokens":24,"temperature":0.2,"top_p":0.8,
		"output_config":{"format":{"type":"json_schema","schema":{"type":"object"}}},
		"system":"first instruction\n\nsecond instruction","metadata":{"user_id":"fixture-user"},
		"messages":[
			{"role":"user","content":"Find the result"},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"Check the tool"},{"type":"text","text":"Checking"},
				{"type":"tool_use","id":"call-one","name":"lookup","input":{"city":"Paris"}},
				{"type":"tool_use","id":"call-two","name":"list","input":{}}
			]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"call-one","content":[{"type":"text","text":"Result"}]}]},
			{"role":"assistant","content":[{"type":"thinking","thinking":"Finish the response"},{"type":"text","text":"Done"}]}
		],
		"tools":[{"name":"list","input_schema":{"type":"object","properties":{}}},
			{"name":"lookup","description":"Look up a city","input_schema":{"type":"object","properties":{"city":{"type":"string"}}}}]
	}`, string(gotJSON))
}

func TestChatToClaudeRequestRejectsNonPortableToolFiles(t *testing.T) {
	got, err := convertChatToClaudeRequest([]byte(`{
		"messages":[{"role":"tool","tool_call_id":"fixture-tool","content":[{"type":"input_file","file_id":"fixture-provider-file"}]}]
	}`), "resolved-claude-model", false)
	require.ErrorContains(t, err, "provider file IDs are not portable")
	require.Nil(t, got)
}
