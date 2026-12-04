package common

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/providers"
	"github.com/stretchr/testify/require"
)

func TestHandleClaudeStreamCommitsContentAndCollectsUsage(t *testing.T) {
	const stream = `event: message_start
data: {"type":"message_start","message":{"id":"msg_forecast","type":"message","role":"assistant","model":"example-model","content":[],"usage":{"input_tokens":20,"cache_read_input_tokens":5}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Sunny."}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"input_tokens":20,"output_tokens":4}}

event: message_stop
data: {"type":"message_stop"}

`
	writer := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(writer)
	request := []byte(`{"model":"example-model","messages":[{"role":"user","content":"What is the forecast?"},{"role":"assistant","content":[{"type":"text","text":"Forecast: "}]}]}`)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(request))))
	env := &config.EnvConfig{LogLevel: "info", EnableResponseLogs: true, SSEDebugLevel: "summary"}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(stream)),
	}
	usage, err := HandleStreamResponse(c, resp, &providers.ClaudeProvider{}, env, time.Now(), &config.UpstreamConfig{}, request,
		"example-model", StreamPreflightTimeouts{FirstContentTimeoutMs: 2000, InactivityTimeoutMs: 2000})
	require.NoError(t, err)
	require.NotNil(t, usage)
	require.Equal(t, 20, usage.InputTokens)
	require.Equal(t, 4, usage.OutputTokens)
	require.Equal(t, 5, usage.CacheReadInputTokens)
	require.Equal(t, "text/event-stream", writer.Header().Get("Content-Type"))
	require.Equal(t, "no-cache", writer.Header().Get("Cache-Control"))
	require.True(t, writer.Flushed)
	body := writer.Body.String()
	require.Equal(t, 1, strings.Count(body, "event: message_start"))
	require.Equal(t, 1, strings.Count(body, "event: message_stop"))
	require.Contains(t, body, `"text":"Sunny."`)
	require.NotContains(t, body, "Forecast: ")
}

func TestHandleClaudeEmptyStreamLeavesWriterUncommitted(t *testing.T) {
	writer := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(writer)
	response := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(": keepalive\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")),
	}
	usage, err := HandleStreamResponse(c, response, &providers.ClaudeProvider{}, &config.EnvConfig{}, time.Now(),
		&config.UpstreamConfig{}, nil, "example-model", StreamPreflightTimeouts{})
	require.ErrorIs(t, err, ErrEmptyStreamResponse)
	require.Nil(t, usage)
	require.False(t, writer.Flushed)
	require.Empty(t, writer.Header().Get("Content-Type"))
	require.Empty(t, writer.Body.String())
}

func TestCommittedClaudeStreamReportsErrorsAndIdleTimeout(t *testing.T) {
	upstreamError := errors.New("test upstream closed the stream")
	for _, tt := range []struct {
		name      string
		upstream  error
		timeouts  StreamPreflightTimeouts
		wantError error
	}{
		{name: "upstream error", upstream: upstreamError, wantError: upstreamError},
		{name: "idle timeout", timeouts: StreamPreflightTimeouts{InactivityTimeoutMs: 5}, wantError: ErrStreamPostCommitStalled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			writer := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(writer)
			env := &config.EnvConfig{}
			errorsFromProvider := make(chan error, 1)
			if tt.upstream != nil {
				errorsFromProvider <- tt.upstream
			}
			usage, err := ProcessStreamEvents(c, httpbridge.Writer(c), writer, nil, errorsFromProvider, NewStreamContext(env), env,
				time.Now(), nil, tt.timeouts)
			require.ErrorIs(t, err, tt.wantError)
			require.Nil(t, usage)
			require.Contains(t, writer.Body.String(), "event: error")
			require.True(t, writer.Flushed)
		})
	}
}
