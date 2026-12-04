package chat

import (
	"io"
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

func TestChatStreamPreflightTimeoutsLeaveClientUncommitted(t *testing.T) {
	for _, tc := range []struct {
		name, prefix string
		want         error
	}{
		{"first content", `data: {"choices":[],"usage":{"prompt_tokens":7}}` + "\n\n", common.ErrStreamFirstContentTimeout},
		{"activity after first content", `data: {"choices":[{"delta":{"content":"fixture first token"}}]}` + "\n\n", common.ErrStreamStalled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reader, writer := io.Pipe()
				defer reader.Close()
				defer writer.Close()
				go func() { _, _ = io.WriteString(writer, tc.prefix) }()
				recorder := httptest.NewRecorder()
				c, _ := httpbridge.TestContext(recorder)
				httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
				response := &http.Response{Body: reader}
				usage, err := handleStreamSuccess(c, response, "openai", &config.EnvConfig{}, time.Now(), "fixture-model",
					common.StreamPreflightTimeouts{FirstContentTimeoutMs: 30, InactivityTimeoutMs: 50})
				require.ErrorIs(t, err, tc.want)
				assert.Nil(t, usage)
				assert.False(t, recorder.Flushed)
				assert.Empty(t, recorder.Body.String())
				assert.Empty(t, recorder.Header().Get("Content-Type"))
			})
		})
	}
}

func TestChatPreflightTracksContentAndKeepsBufferedToolArguments(t *testing.T) {
	const text = `data: {"choices":[{"delta":{"content":"fixture first token"}}]}` + "\n\n"
	const start = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_fixture","type":"function","function":{"name":"weather","arguments":"{\"city\":"}}]}}]}` + "\n\n"
	const finish = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"Paris\"}"}}]}}]}` + "\n\n"
	for _, tc := range []struct {
		name, wire string
		tool       bool
	}{
		{"text activity", text + `data: {"choices":[{"delta":{"content":"fixture second token"}}]}` + "\n\n", false},
		{"tool activity and completion", start + finish, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observer := &common.StreamTimeoutObserver{}
			body := io.NopCloser(strings.NewReader(tc.wire))
			defer body.Close()
			preflight, _, _, err := preflightChatStream(&http.Response{Body: body}, "openai",
				common.StreamPreflightTimeouts{FirstContentTimeoutMs: 1000, InactivityTimeoutMs: 1000}, observer)
			require.NoError(t, err)
			require.NotNil(t, preflight)
			assert.Equal(t, tc.wire, string(preflight.buffered))
			assert.Empty(t, preflight.malformedToolName)
			assert.True(t, observer.HasFirstContent())
			assert.Equal(t, tc.tool, observer.SawToolCall())
		})
	}
}

func TestChatPreflightReturnsRequestErrorFromSSE(t *testing.T) {
	const wire = `data: {"error":{"type":"invalid_request_error","param":"messages","message":"fixture input was rejected"}}` + "\n\n"
	body := io.NopCloser(strings.NewReader(wire))
	defer body.Close()
	result, _, _, err := preflightChatStream(&http.Response{Body: body}, "openai", common.StreamPreflightTimeouts{})
	var rejected *common.UpstreamRequestRejectedError
	require.ErrorAs(t, err, &rejected)
	assert.Equal(t, "invalid_request_error", rejected.Type)
	assert.Equal(t, "fixture input was rejected", rejected.Message)
	require.NotNil(t, result)
	assert.Equal(t, wire, string(result.buffered))
}

func TestChatPreflightIgnoresMalformedAndEmptyProviderDeltas(t *testing.T) {
	for _, tc := range []struct{ service, empty, text string }{
		{"claude", `{"type":"content_block_delta","delta":{"type":"text_delta","text":""}}`, `{"type":"content_block_delta","delta":{"type":"text_delta","text":"fixture"}}`},
		{"responses", `{"type":"response.output_text.delta","delta":""}`, `{"type":"response.output_text.delta","delta":"fixture"}`},
	} {
		t.Run(tc.service, func(t *testing.T) {
			lines := []string{"event: fixture", "data: [DONE]", "data: {malformed", "data: " + tc.empty}
			assert.False(t, chatStreamHasSemanticContent(lines, tc.service))
			assert.True(t, chatStreamHasSemanticContent(append(lines, "data: "+tc.text), tc.service))
		})
	}
}
