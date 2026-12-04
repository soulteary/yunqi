package converters

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestChatToResponsesPreservesConversationAndGenerationSettings(t *testing.T) {
	request := []byte(`{
		"model":"catalog-model","stream":true,"max_completion_tokens":80,"temperature":0.25,"top_p":0.9,"user":"test-user",
		"response_format":{"type":"json_object"},"reasoning_effort":"disabled","reasoning":{"effort":"high","summary":"auto"},
		"messages":[
			{"role":"system","content":"Be concise"},
			{"role":"system","content":[{"type":"text","text":"Use plain language"}]},
			{"role":"user","content":"Read the forecast"},
			{"role":"user","content":[{"type":"text","text":"Compare these graphs"},{"type":"image_url","image_url":{"url":"https://media.example.test/forecast.png","detail":"high"}},{"type":"image_url","image_url":"https://media.example.test/today.png"}]},
			{"role":"assistant","content":[{"type":"text","text":"Checking"},{"type":"refusal","refusal":"No other datasets"}],"tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup_forecast"}}]},
			{"role":"tool","tool_call_id":"call_1","content":"Rain"},
			{"role":"assistant","content":"Take an umbrella"},
			{"role":"assistant","content":null}
		],
		"tools":[{"type":"unsupported"},{"type":"function","function":{"name":"lookup_forecast","description":"Read the forecast","parameters":{"type":"object","properties":{}}}}],
		"tool_choice":"auto","parallel_tool_calls":false
	}`)
	result := ConvertChatRequestToResponsesRequest(request)
	require.True(t, gjson.ValidBytes(result))
	body := gjson.ParseBytes(result)
	require.Equal(t, "catalog-model", body.Get("model").String())
	require.True(t, body.Get("stream").Bool())
	require.EqualValues(t, 80, body.Get("max_output_tokens").Int())
	require.Equal(t, 0.25, body.Get("temperature").Float())
	require.Equal(t, 0.9, body.Get("top_p").Float())
	require.Equal(t, "test-user", body.Get("user").String())
	require.Equal(t, "json_object", body.Get("text.format.type").String())
	require.Equal(t, "Be concise\nUse plain language", body.Get("instructions").String())
	require.JSONEq(t, `{"effort":"none","summary":"auto"}`, body.Get("reasoning").Raw)
	require.Equal(t, "auto", body.Get("tool_choice").String())
	require.Equal(t, gjson.False, body.Get("parallel_tool_calls").Type)
	require.JSONEq(t, `[{"type":"function","name":"lookup_forecast","description":"Read the forecast","parameters":{"type":"object","properties":{}}}]`, body.Get("tools").Raw)
	require.JSONEq(t, `[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"Read the forecast"}]},
		{"type":"message","role":"user","content":[{"type":"input_text","text":"Compare these graphs"},{"type":"input_image","image_url":{"url":"https://media.example.test/forecast.png","detail":"high"}},{"type":"input_image","image_url":"https://media.example.test/today.png"}]},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Checking"},{"type":"refusal","refusal":"No other datasets"}]},
		{"type":"function_call","call_id":"call_1","name":"lookup_forecast","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_1","output":"Rain"},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Take an umbrella"}]},
		{"type":"message","role":"assistant","content":[]}
	]`, body.Get("input").Raw)
}

func TestResponsesToChatJoinsOutputAndRetainsToolCallsAndUsage(t *testing.T) {
	response := []byte(`{
		"id":"resp_forecast","created_at":1700000000,"model":"upstream-model","status":"completed",
		"output":[
			{"type":"message","content":[{"type":"output_text","text":"Checking forecast"},{"type":"output_text","text":""},{"type":"refusal","refusal":"ignored"}]},
			{"type":"reasoning","summary":[{"type":"summary_text","text":"Review the dates"},{"type":"summary_text","text":"Check location"}]},
			{"type":"message","content":[{"type":"text","text":"Two locations found"}]},
			{"type":"function_call","call_id":"call_city","name":"lookup_forecast","arguments":"{\"city\":\"Test City\"}"},
			{"type":"function_call","call_id":"call_default","name":"lookup_default_forecast"}
		],
		"usage":{"input_tokens":20,"output_tokens":10}
	}`)
	result := ConvertResponsesResponseToChatResponse(response, "client-model")
	require.JSONEq(t, `{
		"id":"resp_forecast","object":"chat.completion","created":1700000000,"model":"client-model",
		"choices":[{"index":0,"finish_reason":"tool_calls","message":{
			"role":"assistant","content":"Checking forecast\nTwo locations found","reasoning_content":"Review the dates\nCheck location",
			"tool_calls":[{"index":0,"id":"call_city","type":"function","function":{"name":"lookup_forecast","arguments":"{\"city\":\"Test City\"}"}},
			              {"index":1,"id":"call_default","type":"function","function":{"name":"lookup_default_forecast","arguments":"{}"}}]
		}}],"usage":{"prompt_tokens":20,"completion_tokens":10,"total_tokens":30}
	}`, string(result))
}

func TestResponsesToChatPreservesIncompleteStatusAndExplicitTokenTotal(t *testing.T) {
	response := []byte(`{
		"id":"resp_incomplete","created":1700000010,"model":"upstream-model","status":"incomplete",
		"output":[{"type":"function_call","call_id":"call_pending","name":"lookup_forecast"}],
		"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":18}
	}`)
	body := gjson.ParseBytes(ConvertResponsesResponseToChatResponse(response, ""))
	require.Equal(t, "upstream-model", body.Get("model").String())
	require.EqualValues(t, 1700000010, body.Get("created").Int())
	require.Equal(t, "length", body.Get("choices.0.finish_reason").String())
	require.Equal(t, "call_pending", body.Get("choices.0.message.tool_calls.0.id").String())
	require.Equal(t, "null", body.Get("choices.0.message.content").Raw)
	require.EqualValues(t, 18, body.Get("usage.total_tokens").Int())
}
