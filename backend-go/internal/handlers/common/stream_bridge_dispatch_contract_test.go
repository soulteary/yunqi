package common

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestStreamBridgePreservesProviderTerminalUsage(t *testing.T) {
	for _, tc := range []struct {
		name, service, stream, contentType string
		id                                 string
		input, output                      int64
	}{
		{
			name: "Claude message", service: "claude", stream: claudeStreamSSE, contentType: "text/event-stream; charset=utf-8",
			id: "msg_1", input: 25, output: 42,
		},
		{
			name: "Copilot Responses alias with mislabeled SSE", service: "copilot", stream: responsesStreamSSE, contentType: "application/json",
			id: "resp_1", input: 7, output: 3,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := httpbridge.TestContext(httptest.NewRecorder())
			body := strings.ReplaceAll(tc.stream, "\n", "\r\n")
			resp := &http.Response{Header: http.Header{"Content-Type": {tc.contentType}}, Body: io.NopCloser(strings.NewReader(body))}
			payload, err := ReadUpstreamNonStreamBody(c, resp, tc.service)
			require.NoError(t, err)
			require.True(t, gjson.ValidBytes(payload))
			assert.Equal(t, tc.id, gjson.GetBytes(payload, "id").String())
			assert.Equal(t, tc.input, gjson.GetBytes(payload, "usage.input_tokens").Int())
			assert.Equal(t, tc.output, gjson.GetBytes(payload, "usage.output_tokens").Int())
		})
	}
}

func TestStreamBridgeDoesNotReturnPartialPayloadOnReadFailure(t *testing.T) {
	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	readErr := errors.New("fixture read failure")
	body := io.MultiReader(strings.NewReader("data: fixture\n\n"), iotest.ErrReader(readErr))
	resp := &http.Response{Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(body)}
	payload, err := ReadUpstreamNonStreamBody(c, resp, "responses")
	assert.ErrorIs(t, err, readErr)
	assert.Nil(t, payload)
}
