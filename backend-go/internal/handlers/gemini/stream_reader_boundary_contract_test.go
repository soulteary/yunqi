package gemini

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGeminiStreamLineReaderReassemblesChunksAndFlushesFinalLine(t *testing.T) {
	chunks := make(chan []byte, 2)
	chunks <- []byte("data: first")
	chunks <- []byte(" answer\n\ndata: final answer")
	close(chunks)
	reader := newStreamLineReader(chunks, nil, &common.StreamTimeoutObserver{})
	for _, want := range []string{"data: first answer", "", "data: final answer"} {
		line, eof, err, expired := reader.NextLine(time.Second)
		require.NoError(t, err)
		assert.Equal(t, want, line)
		assert.False(t, eof)
		assert.False(t, expired)
	}
	line, eof, err, expired := reader.NextLine(time.Second)
	require.NoError(t, err)
	assert.Empty(t, line)
	assert.True(t, eof)
	assert.False(t, expired)
}

func TestGeminiStreamLineReaderReturnsBufferedTailAndErrors(t *testing.T) {
	streamError := errors.New("fixture upstream read failed")
	for _, tc := range []struct {
		name   string
		reader *streamLineReader
		want   error
	}{
		{"stored failure", &streamLineReader{remainder: "data: tail", err: streamError}, streamError},
		{"stored EOF", &streamLineReader{remainder: "data: tail", eof: true}, nil},
		{"current failure", &streamLineReader{remainder: "data: tail", errChan: geminiFixtureErrorChannel(streamError)}, streamError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line, eof, err, expired := tc.reader.NextLine(time.Second)
			assert.ErrorIs(t, err, tc.want)
			assert.Equal(t, "data: tail", line)
			assert.False(t, eof)
			assert.False(t, expired)
			line, eof, err, expired = tc.reader.NextLine(time.Second)
			assert.ErrorIs(t, err, tc.want)
			assert.Empty(t, line)
			assert.True(t, eof)
			assert.False(t, expired)
		})
	}
	errChannel := make(chan error)
	close(errChannel)
	reader := newStreamLineReader(nil, errChannel)
	line, eof, err, expired := reader.NextLine(time.Second)
	require.ErrorContains(t, err, "errChan closed unexpectedly")
	assert.Empty(t, line)
	assert.True(t, eof)
	assert.False(t, expired)
}

func geminiFixtureErrorChannel(err error) <-chan error {
	channel := make(chan error, 1)
	channel <- err
	return channel
}

func TestGeminiStreamLineReaderTimesOutWhenNoBytesArrive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		reader := newStreamLineReader(nil, nil)
		line, eof, err, timedOut := reader.NextLine(25 * time.Millisecond)
		require.NoError(t, err)
		assert.Empty(t, line)
		assert.False(t, eof)
		assert.True(t, timedOut)
		assert.Equal(t, 25*time.Millisecond, time.Since(started))
	})
}

func TestGeminiStreamPreflightTimeoutsDoNotCommitClientResponse(t *testing.T) {
	for _, tc := range []struct {
		name, wire string
		want       error
	}{
		{"first content", `data: {"usageMetadata":{"promptTokenCount":6}}` + "\n\n", common.ErrStreamFirstContentTimeout},
		{"activity after first content", `data: {"candidates":[{"content":{"parts":[{"text":"fixture first token"}]}}]}` + "\n\n", common.ErrStreamStalled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reader, writer := io.Pipe()
				defer reader.Close()
				defer writer.Close()
				go func() { _, _ = io.WriteString(writer, tc.wire) }()
				recorder := httptest.NewRecorder()
				c, _ := httpbridge.TestContext(recorder)
				httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1beta/models/fixture:streamGenerateContent", nil))
				usage, err := handleStreamSuccess(c, &http.Response{Body: reader}, "gemini", &config.EnvConfig{}, time.Now(), "fixture-model",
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
