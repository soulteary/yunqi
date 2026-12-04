package chat

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChatStreamEntryTranslatesClaudeAndResponsesUsage(t *testing.T) {
	const claude = "event: content_block_start\n" +
		`data: {"type":"content_block_start","content_block":{"type":"text","text":""}}` + "\n\n" +
		`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"fixture answer"}}` + "\n\n" +
		`data: {"type":"content_block_delta"}` + "\n\n" +
		`data: {"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":""}}` + "\n\n" +
		`data: {"type":"content_block_start","content_block":{"type":"search_result","title":"Fixture source","url":"https://source.example.test"}}` + "\n\n" +
		"data: {malformed\n\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":8,"output_tokens":3}}` + "\n\n" +
		"data: [DONE]"
	const responses = `data: {"type":"response.output_text.delta","delta":"fixture answer"}` + "\n\n" +
		`data: {"type":"response.completed","response":{"usage":{"input_tokens":8,"output_tokens":3}}}` + "\n\n"
	for _, tc := range []struct{ service, wire string }{{"claude", claude}, {"responses", responses}} {
		t.Run(tc.service, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
			upstream := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.wire))}
			usage, err := handleStreamSuccess(c, upstream, tc.service, &config.EnvConfig{}, time.Now(), "fixture-model",
				common.StreamPreflightTimeouts{FirstContentTimeoutMs: 1000, InactivityTimeoutMs: 1000})
			require.NoError(t, err)
			require.NotNil(t, usage)
			assert.Equal(t, 8, usage.InputTokens)
			assert.Equal(t, 3, usage.OutputTokens)
			assert.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
			assert.True(t, recorder.Flushed)
			wire := recorder.Body.String()
			assert.Contains(t, wire, "fixture answer")
			assert.Contains(t, wire, `"finish_reason":"stop"`)
			assert.Equal(t, 1, strings.Count(wire, "data: [DONE]"))
			if tc.service == "claude" {
				assert.Contains(t, wire, "https://source.example.test")
			}
		})
	}
}

func TestChatStreamEntryKeepsDeliveryWhenProviderStallsAfterCommit(t *testing.T) {
	for _, tc := range []struct{ service, line string }{
		{"claude", `data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"fixture text"}}`},
		{"responses", `data: {"type":"response.output_text.delta","delta":"fixture text"}`},
		{"openai", `data: {"choices":[{"delta":{"content":"fixture text"}}]}`},
	} {
		t.Run(tc.service, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reader, writer := io.Pipe()
				defer reader.Close()
				defer writer.Close()
				go func() { _, _ = io.WriteString(writer, strings.Repeat(tc.line+"\n\n", 2)) }()
				recorder := httptest.NewRecorder()
				c, _ := httpbridge.TestContext(recorder)
				httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
				response := &http.Response{Body: reader}
				usage, err := handleStreamSuccess(c, response, tc.service, &config.EnvConfig{}, time.Now(), "fixture-model",
					common.StreamPreflightTimeouts{FirstContentTimeoutMs: 30, InactivityTimeoutMs: 50})
				require.ErrorIs(t, err, common.ErrStreamPostCommitStalled)
				assert.Nil(t, usage)
				assert.True(t, recorder.Flushed)
				assert.Contains(t, recorder.Body.String(), "fixture text")
				assert.NotContains(t, recorder.Body.String(), "data: [DONE]")
			})
		})
	}
}

func TestChatStreamEntryRejectsMalformedToolBeforeWriting(t *testing.T) {
	const wire = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_fixture","type":"function","function":{"name":"Read"}}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"file_path\":"}}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n"
	recorder := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	response := &http.Response{Body: io.NopCloser(strings.NewReader(wire))}
	defer response.Body.Close()
	usage, err := handleStreamSuccess(c, response, "openai", &config.EnvConfig{}, time.Now(), "fixture-model", common.StreamPreflightTimeouts{InactivityTimeoutMs: 1000})
	require.ErrorIs(t, err, common.ErrEmptyStreamResponse)
	assert.Nil(t, usage)
	assert.False(t, recorder.Flushed)
	assert.Empty(t, recorder.Body.String())
}

func TestChatStreamDevelopmentLoggingRedactsSecretFields(t *testing.T) {
	manager := setupChatTestConfigManager(t, nil)
	previous := config.RuntimeBodyLogging()
	_, err := manager.UpdateBodyLogging("chat-fixture", "", config.BodyLoggingSettings{ResponseBodies: true, MaxBytes: 2048})
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := manager.UpdateBodyLogging("chat-fixture", "", previous)
		assert.NoError(t, err)
	})
	const secret = "fixture-private-log-value"
	const wire = `data: {"choices":[{"delta":{"content":"fixture answer"}}],"authorization":"` + secret + "\"}\n\n" +
		"data: [DONE]\n\n"
	recorder := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	response := &http.Response{Body: io.NopCloser(strings.NewReader(wire))}
	defer response.Body.Close()
	var output bytes.Buffer
	original := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(original) })

	env := &config.EnvConfig{Env: "development", EnableResponseLogs: true}
	_, err = handleStreamSuccess(c, response, "openai", env, time.Now(), "fixture-model", common.StreamPreflightTimeouts{InactivityTimeoutMs: 1000})
	require.NoError(t, err)
	assert.Contains(t, recorder.Body.String(), "fixture answer")
	log.SetOutput(original)
	assert.Contains(t, output.String(), `"authorization":"[REDACTED]"`)
	assert.NotContains(t, output.String(), secret)
}
