package responses

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponsesConversationPreviewOmitsContextAndRetryNoise(t *testing.T) {
	for _, tc := range []struct {
		name, text, want string
	}{
		{name: "only whitespace", text: " \t"},
		{name: "retry prompt", text: "[Your previous response had no visible output. Please continue and produce a user-visible response.]"},
		{name: "injected context prefix", text: "# AGENTS.md instructions\nFixture project settings."},
		{name: "tag-only context", text: "<fixture-metadata>config</fixture-metadata>"},
		{name: "unclosed injected tag", text: "Keep this question. <system-reminder>background configuration", want: "Keep this question."},
		{name: "paired command metadata", text: "<command-name>fixture</command-name> Keep this turn.", want: "Keep this turn."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, extractLastResponsesUserInput(tc.text))
			if tc.want == "" {
				assert.Zero(t, countResponsesUserMessages(tc.text))
			}
		})
	}
	input := []interface{}{
		map[string]interface{}{"role": "assistant", "content": "assistant fixture"},
		map[string]interface{}{"role": "user", "content": []interface{}{
			map[string]interface{}{"type": "input_text", "text": "<system-reminder>configuration</system-reminder>"},
			map[string]interface{}{"type": "input_image"},
		}},
		map[string]interface{}{"role": "user", "content": []interface{}{
			map[string]interface{}{"type": "input_text", "text": "public first"},
			map[string]interface{}{"type": "input_text", "text": "public second"},
		}},
	}
	assert.Equal(t, []string{"public first\npublic second"}, extractRecentResponsesUserInputs(input))
	assert.Empty(t, extractResponsesUserInputMessages(map[string]interface{}{"role": "user", "content": "unsupported input shape"}))
	assert.Empty(t, extractResponsesContentTexts(42))
}

func TestResponsesStreamErrorNormalizesProviderErrorShapes(t *testing.T) {
	for _, tc := range []struct {
		name, payload, event, message, code string
	}{
		{name: "bare error event", payload: `{}`, event: "error", message: "upstream returned a Responses error event"},
		{name: "string error", payload: `{"type":"response.failed","error":"fixture string error"}`, message: "fixture string error"},
		{name: "top-level message", payload: `{"type":"response.error","message":"fixture busy","code":"temporarily_unavailable"}`,
			message: "fixture busy", code: "temporarily_unavailable"},
		{name: "nested provider error", payload: `{"response":{"error":{"message":"fixture provider error","code":"overloaded"}}}`,
			message: "fixture provider error", code: "overloaded"},
		{name: "failed provider status", payload: `{"response":{"status":"failed"}}`, message: "upstream response failed"},
		{name: "numeric code", payload: `{"error":{"message":"fixture numeric provider error"},"code":429}`,
			message: "fixture numeric provider error", code: "429"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, ok := detectAnyUpstreamStreamError("data: "+tc.payload+"\n\n", tc.event)
			require.True(t, ok)
			assert.Equal(t, tc.message, info.Message)
			assert.Equal(t, tc.code, info.Code)
			assert.Contains(t, formatResponsesErrorDiagnostic(info), tc.message)
		})
	}
	defaults := buildResponsesFailureEvent(responsesStreamErrorInfo{}, "gateway", 3, "resp_fixture")
	assert.True(t, strings.HasPrefix(defaults, "event: response.failed\n"))
	assert.Contains(t, defaults, `"code":"upstream_error"`)
	assert.Contains(t, defaults, `"type":"server_error"`)
	assert.Contains(t, defaults, `"message":"upstream generation failed"`)
}
