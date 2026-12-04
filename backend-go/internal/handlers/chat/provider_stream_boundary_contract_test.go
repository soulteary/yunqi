package chat

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChatResponsesStreamKeepsPrefetchedTextAndSkipsInvalidFrames(t *testing.T) {
	prefetched := []byte("event: response.output_text.de")
	ending := strings.Join([]string{
		"lta\ndata: {\"delta\":\"fixture reply\"}",
		`data: {"type":"response.output_text.delta","delta":""}`,
		`data: {invalid`,
		`data: {"type":"response.function_call_arguments.delta","delta":""}`,
		`data: {"type":"response.output_item.added","item":{"type":"message"}}`,
		`data: [DONE]`,
		"",
	}, "\n\n")
	recorder := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(recorder)
	buffer := common.NewLimitedLogBuffer(1024)
	upstream := &http.Response{Body: io.NopCloser(strings.NewReader(ending))}
	usage, err := streamResponsesToChat(c, upstream, recorder, "fixture-model", buffer, true, prefetched,
		common.StreamPreflightTimeouts{InactivityTimeoutMs: 1000}, common.NewStreamProgressLogger("test", time.Now(), false))
	require.NoError(t, err)
	assert.Nil(t, usage)
	assert.Equal(t, string(prefetched)+ending, buffer.String())
	assert.True(t, recorder.Flushed)
	assert.Equal(t, 1, strings.Count(recorder.Body.String(), "data: [DONE]"))
	chunks := decodeChatContractChunks(t, recorder.Body.String())
	require.Len(t, chunks, 2)
	assert.Equal(t, "assistant", chunks[0].Choices[0].Delta.Role)
	assert.Equal(t, "fixture reply", chunks[1].Choices[0].Delta.Content)
}

func TestChatProviderStreamsAbortRepetitionWithTerminalError(t *testing.T) {
	const phrase = "The same full paragraph is returned to the fixture repeatedly without advancing the answer. " +
		"The following text is deliberately identical to the last complete paragraph. "
	for _, tc := range []struct {
		name, frame string
		convert     chatStreamConverter
	}{
		{"Responses", `data: {"type":"response.output_text.delta","delta":%q}` + "\n\n", streamResponsesToChat},
		{"Claude", `data: {"type":"content_block_delta","delta":{"type":"text_delta","text":%q}}` + "\n\n", streamClaudeToChat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := strings.Repeat(fmt.Sprintf(tc.frame, phrase), 40)
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			upstream := &http.Response{Body: io.NopCloser(strings.NewReader(fixture))}
			usage, err := tc.convert(c, upstream, recorder, "fixture-model", nil, false, nil,
				common.StreamPreflightTimeouts{InactivityTimeoutMs: 1000}, common.NewStreamProgressLogger("test", time.Now(), false))
			require.ErrorIs(t, err, common.ErrStreamRepetitionLoop)
			assert.Nil(t, usage)
			assert.True(t, recorder.Flushed)
			wire := recorder.Body.String()
			assert.Contains(t, wire, `"code":"stream_repetition_loop"`)
			assert.True(t, strings.HasSuffix(wire, "data: [DONE]\n\n"))
			assert.Equal(t, 1, strings.Count(wire, "data: [DONE]"))
			assert.Less(t, strings.Count(wire, phrase), 40)
		})
	}
}

func TestChatCommittedProviderStreamsHonorReadDeadline(t *testing.T) {
	for _, provider := range []struct {
		name    string
		convert chatStreamConverter
	}{
		{"Responses", streamResponsesToChat},
		{"Claude", streamClaudeToChat},
	} {
		for _, tc := range []struct {
			name      string
			timeoutMs int
			reads     int
		}{
			{"elapsed", 0, 0},
			{"body deadline", 1000, 1},
		} {
			t.Run(provider.name+" "+tc.name, func(t *testing.T) {
				recorder := httptest.NewRecorder()
				c, _ := httpbridge.TestContext(recorder)
				body := &chatStreamDeadlineFixture{}
				usage, err := provider.convert(c, &http.Response{Body: body}, recorder, "fixture-model", nil, false, nil,
					common.StreamPreflightTimeouts{InactivityTimeoutMs: tc.timeoutMs}, common.NewStreamProgressLogger("test", time.Now(), false))
				require.ErrorIs(t, err, common.ErrStreamPostCommitStalled)
				assert.Nil(t, usage)
				assert.Empty(t, recorder.Body.String())
				assert.Equal(t, tc.reads, body.reads)
				if tc.reads != 0 {
					assert.Positive(t, body.timeout)
					assert.LessOrEqual(t, body.timeout, time.Second)
				}
			})
		}
	}
}

type chatStreamConverter func(fiber.Ctx, *http.Response, http.Flusher, string, *common.LimitedLogBuffer, bool, []byte, common.StreamPreflightTimeouts, *common.StreamProgressLogger) (*types.Usage, error)

type chatStreamDeadlineFixture struct {
	reads   int
	timeout time.Duration
}

func (*chatStreamDeadlineFixture) Read([]byte) (int, error) { return 0, io.EOF }
func (*chatStreamDeadlineFixture) Close() error             { return nil }

func (body *chatStreamDeadlineFixture) ReadWithTimeout(_ []byte, timeout time.Duration) (int, error, bool) {
	body.reads++
	body.timeout = timeout
	return 0, nil, true
}
