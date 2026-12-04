package common

import (
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStreamWriteFailureStillCollectsRemainingProviderUsage(t *testing.T) {
	for _, tc := range []struct {
		name, initial string
		bufferedTool  bool
	}{
		{
			name:    "text delta",
			initial: "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"fixture text\"}}\n\n",
		},
		{
			name:         "buffered tool block",
			initial:      "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"name\":\"clock\",\"input\":{}}}\n\n",
			bufferedTool: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := &config.EnvConfig{}
			rec := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(rec)
			writer := &streamFixtureBrokenWriter{ResponseWriter: httpbridge.Writer(c)}
			stream := NewStreamContext(env)
			events := make(chan string, 5)
			events <- tc.initial
			if tc.bufferedTool {
				events <- "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"
			}
			events <- "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"input_tokens\":32,\"output_tokens\":12}}\n\n"
			events <- "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
			close(events)

			usage, err := ProcessStreamEvents(c, writer, rec, events, nil, stream, env, time.Now(), nil, StreamPreflightTimeouts{})
			require.NoError(t, err)
			require.NotNil(t, usage)
			assert.True(t, stream.ClientGone)
			assert.Equal(t, 1, writer.writes)
			assert.Equal(t, 32, usage.InputTokens)
			assert.Equal(t, 12, usage.OutputTokens)
		})
	}
}

func TestStreamDoesNotWriteTerminalErrorAfterClientDisconnect(t *testing.T) {
	env := &config.EnvConfig{}
	rec := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(rec)
	writer := &streamFixtureBrokenWriter{ResponseWriter: httpbridge.Writer(c)}
	stream := NewStreamContext(env)
	stream.ClientGone = true
	failure := errors.New("fixture upstream read failure")
	errs := make(chan error, 1)
	errs <- failure
	usage, err := ProcessStreamEvents(c, writer, rec, nil, errs, stream, env, time.Now(), nil, StreamPreflightTimeouts{})
	assert.ErrorIs(t, err, failure)
	assert.Nil(t, usage)
	assert.Zero(t, writer.writes)
}

type streamFixtureBrokenWriter struct {
	httpbridge.ResponseWriter
	writes int
}

func (w *streamFixtureBrokenWriter) Write([]byte) (int, error) {
	w.writes++
	return 0, errors.New("broken pipe")
}
