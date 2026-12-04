package chat

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChatResponsesStreamRetainsEventNameAcrossReadBoundary(t *testing.T) {
	for _, tc := range []struct{ name, lineEnd string }{{"LF", "\n"}, {"CRLF", "\r\n"}} {
		t.Run(tc.name, func(t *testing.T) {
			prefetched := []byte("event: response.output_text.delta" + tc.lineEnd)
			remaining := strings.Join([]string{
				`data: {"delta":"fixture reply"}`,
				"",
				"event: provider-heartbeat",
				"",
				`data: {"type":"response.completed","response":{"usage":{"input_tokens":8,"output_tokens":3}}}`,
				"",
				"",
			}, tc.lineEnd)
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			upstream := &http.Response{Body: io.NopCloser(strings.NewReader(remaining))}
			usage, err := streamResponsesToChat(c, upstream, recorder, "fixture-model", nil, false, prefetched,
				common.StreamPreflightTimeouts{InactivityTimeoutMs: 1000}, common.NewStreamProgressLogger("test", time.Now(), false))
			require.NoError(t, err)
			require.NotNil(t, usage)
			assert.Equal(t, 8, usage.InputTokens)
			assert.Equal(t, 3, usage.OutputTokens)
			wire := recorder.Body.String()
			assert.Equal(t, 1, strings.Count(wire, "data: [DONE]"))
			chunks := decodeChatContractChunks(t, wire)
			require.Len(t, chunks, 3)
			assert.Equal(t, "assistant", chunks[0].Choices[0].Delta.Role)
			assert.Equal(t, "fixture reply", chunks[1].Choices[0].Delta.Content)
			assert.Equal(t, "stop", chunks[2].Choices[0].FinishReason)
		})
	}
}
