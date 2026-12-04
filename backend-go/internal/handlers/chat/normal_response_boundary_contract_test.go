package chat

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/racing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const chatNormalFixture = `{"id":"chatcmpl_fixture","choices":[{"message":{"role":"assistant","content":"fixture answer"}}]}`
const responsesNormalFixture = `{"id":"resp_fixture","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"fixture answer"}]}]}`

func TestChatNormalResponsesRejectEmptyAndInvalidProviderBodies(t *testing.T) {
	for _, tc := range []struct {
		service, name, body string
		want                error
	}{
		{"claude", "invalid JSON", `{"content":`, common.ErrInvalidResponseBody},
		{"claude", "empty content", `{"content":[],"usage":{"input_tokens":3}}`, common.ErrEmptyNonStreamResponse},
		{"responses", "empty output", `{"id":"resp_empty","status":"completed","output":[]}`, common.ErrEmptyNonStreamResponse},
		{"openai", "invalid JSON", `{"choices":`, common.ErrInvalidResponseBody},
		{"openai", "empty choice", `{"choices":[],"usage":{"prompt_tokens":7}}`, common.ErrEmptyNonStreamResponse},
		{"gemini", "empty candidates", `{"candidates":[],"usageMetadata":{"promptTokenCount":7}}`, common.ErrEmptyNonStreamResponse},
	} {
		t.Run(tc.service+" "+tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
			upstream := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.body))}
			usage, err := handleSuccess(c, upstream, tc.service, &config.EnvConfig{}, time.Now(), "fixture-model", false, common.StreamPreflightTimeouts{})
			require.ErrorIs(t, err, tc.want)
			assert.Nil(t, usage)
			assert.Empty(t, recorder.Body.String())
			assert.Empty(t, recorder.Header().Get("Content-Type"))
		})
	}
}

func TestChatNormalResponseUsageFollowsActualProviderWire(t *testing.T) {
	const gemini = `{"candidates":[{"content":{"role":"model","parts":[{"text":"fixture answer"}]},"finishReason":"STOP"}],` +
		`"usageMetadata":{"promptTokenCount":13,"candidatesTokenCount":5}}`
	for _, tc := range []struct {
		name, service, wire, body string
		input, output             int
		preserve                  bool
	}{
		{"native Gemini usage", "gemini", "", gemini, 13, 5, true},
		{"Copilot actual Chat protocol", "copilot", "openai", chatNormalFixture, 0, 0, true},
		{"Copilot default Responses protocol", "copilot", "", responsesNormalFixture, 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
			if tc.wire != "" {
				httpbridge.SetValue(c, "copilot_wire_service_type", tc.wire)
			}
			upstream := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"X-Request-Id": {"fixture-upstream-request"}},
				Body: io.NopCloser(strings.NewReader(tc.body))}
			env := &config.EnvConfig{Env: "production", EnableResponseLogs: true}
			usage, err := handleSuccess(c, upstream, tc.service, env, time.Now(), "fixture-model", false, common.StreamPreflightTimeouts{})
			require.NoError(t, err)
			assert.Equal(t, http.StatusOK, recorder.Code)
			assert.Contains(t, recorder.Body.String(), "fixture answer")
			if tc.preserve {
				assert.JSONEq(t, tc.body, recorder.Body.String())
				assert.Equal(t, "fixture-upstream-request", recorder.Header().Get("X-Request-Id"))
			} else {
				assert.Contains(t, recorder.Body.String(), `"object":"chat.completion"`)
			}
			if tc.input == 0 {
				assert.Nil(t, usage)
			} else {
				require.NotNil(t, usage)
				assert.Equal(t, tc.input, usage.InputTokens)
				assert.Equal(t, tc.output, usage.OutputTokens)
			}
		})
	}
}

func TestChatUnsuccessfulProviderRaceDoesNotWriteClientBody(t *testing.T) {
	for _, tc := range []struct {
		name, service, body string
		stream              bool
	}{
		{"Chat JSON", "openai", chatNormalFixture, false},
		{"Responses JSON", "responses", responsesNormalFixture, false},
		{"Chat SSE", "openai", "data: {\"choices\":[{\"delta\":{\"content\":\"fixture\"}}]}\n\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
			gate := racing.NewGate()
			require.True(t, gate.ClaimBy(1))
			httpbridge.SetValue(c, racing.ContextKeyGate, gate)
			upstream := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.body))}
			usage, err := handleSuccess(c, upstream, tc.service, &config.EnvConfig{}, time.Now(), "fixture-model", tc.stream,
				common.StreamPreflightTimeouts{FirstContentTimeoutMs: 1000, InactivityTimeoutMs: 1000})
			require.ErrorIs(t, err, common.ErrRacingSuperseded)
			assert.Nil(t, usage)
			assert.Empty(t, recorder.Body.String())
			assert.Empty(t, recorder.Header().Get("Content-Type"))
		})
	}
}

func TestChatResponseReadFailureDoesNotExposePartialProviderPayload(t *testing.T) {
	recorder := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	readFailure := errors.New("fixture body read failed")
	body := io.NopCloser(io.MultiReader(strings.NewReader(`{"partial":"fixture provider secret"`), iotest.ErrReader(readFailure)))
	usage, err := handleSuccess(c, &http.Response{StatusCode: http.StatusOK, Body: body}, "openai", &config.EnvConfig{}, time.Now(),
		"fixture-model", false, common.StreamPreflightTimeouts{})
	require.ErrorIs(t, err, readFailure)
	assert.Nil(t, usage)
	assert.Equal(t, http.StatusInternalServerError, recorder.Code)
	assert.Contains(t, recorder.Body.String(), "Failed to read response")
	assert.NotContains(t, recorder.Body.String(), "fixture provider secret")
}

func TestChatClaudeResponsePreservesReasoningOnlyAnswerAndLengthStop(t *testing.T) {
	const body = `{"id":"msg_fixture","stop_reason":"max_tokens","content":[null,{"type":"thinking","thinking":"first"},` +
		`{"type":"thinking","thinking":"second"}],"usage":{"input_tokens":11,"output_tokens":8}}`
	var claude map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &claude))
	response := convertClaudeResponseToChat(claude, "fixture-model")
	choices, ok := response["choices"].([]map[string]any)
	require.True(t, ok)
	require.Len(t, choices, 1)
	assert.Equal(t, "length", choices[0]["finish_reason"])
	message, ok := choices[0]["message"].(map[string]any)
	require.True(t, ok)
	assert.Contains(t, message, "content")
	assert.Nil(t, message["content"])
	assert.Equal(t, "first\nsecond", message["reasoning_content"])
}
