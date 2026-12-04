package common

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStreamChunkReaderDrainsBytesBeforeUpstreamReadFailure(t *testing.T) {
	failure := errors.New("fixture read failure")
	body := io.NopCloser(io.MultiReader(strings.NewReader("abcdefgh"), iotest.ErrReader(failure)))
	chunks, errs := StartBodyChunkReader(body, 3, 0, nil)
	reader := NewChunkChannelReadCloser(chunks, errs, body)
	t.Cleanup(func() { _ = reader.Close() })

	data, err := io.ReadAll(reader)
	assert.Equal(t, "abcdefgh", string(data))
	assert.ErrorIs(t, err, failure)
}

func TestStreamChunkReaderTimedReadPreservesBufferedBytes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chunks := make(chan []byte, 2)
		errs := make(chan error, 1)
		reader := NewChunkChannelReadCloser(chunks, errs, nil)
		buf := make([]byte, 2)
		n, err, expired := reader.ReadWithTimeout(buf, 10*time.Millisecond)
		require.NoError(t, err)
		assert.Zero(t, n)
		assert.True(t, expired)

		chunks <- nil
		chunks <- []byte("abc")
		n, err, expired = reader.ReadWithTimeout(buf, 10*time.Millisecond)
		require.NoError(t, err)
		assert.False(t, expired)
		assert.Equal(t, "ab", string(buf[:n]))
		n, err, expired = reader.ReadWithTimeout(buf, 0)
		require.NoError(t, err)
		assert.False(t, expired)
		assert.Equal(t, "c", string(buf[:n]))

		failure := errors.New("fixture terminal failure")
		errs <- failure
		close(chunks)
		n, err, expired = reader.ReadWithTimeout(buf, 10*time.Millisecond)
		assert.Zero(t, n)
		assert.False(t, expired)
		assert.ErrorIs(t, err, failure)

		_, err, expired = reader.ReadWithTimeout(buf, 10*time.Millisecond)
		assert.ErrorIs(t, err, io.EOF)
		assert.False(t, expired)
		assert.NoError(t, reader.Close())
	})
}

func TestStreamPreflightPrefixReplaysBeforeRemainingBody(t *testing.T) {
	failure := errors.New("fixture close failure")
	body := &chunkFixtureBody{Reader: strings.NewReader("body\n"), closeError: failure}
	reader := NewPrefixedReadCloser([]byte("prefix\n"), body)
	text, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Equal(t, "prefix\nbody\n", string(text))
	assert.ErrorIs(t, reader.Close(), failure)
	assert.Equal(t, 1, body.closes)
}

func TestStreamBodyReaderUsesRequestCancellationWhenAvailable(t *testing.T) {
	assert.Nil(t, RequestDone(nil))
	assert.Nil(t, RequestDone(&http.Response{}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.test", nil)
	require.NoError(t, err)
	done := RequestDone(&http.Response{Request: req})
	assert.Equal(t, ctx.Done(), done)
	cancel()
	select {
	case <-done:
	default:
		t.Fatal("upstream request cancellation was not propagated")
	}
}

type chunkFixtureBody struct {
	io.Reader
	closeError error
	closes     int
}

func (b *chunkFixtureBody) Close() error {
	b.closes++
	return b.closeError
}
