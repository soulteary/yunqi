package common

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/providers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommittedClaudeStreamUsesExtendedIdleBudgetForPendingTools(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const pending = "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"name\":\"Read\",\"input\":{}}}\n\n"
		rec := httptest.NewRecorder()
		c, _ := httpbridge.TestContext(rec)
		env := &config.EnvConfig{}
		stream := NewStreamContext(env)
		w := httpbridge.Writer(c)
		ProcessStreamEvent(c, w, rec, pending, stream, env, nil)
		require.True(t, stream.ToolCallTracker.HasPendingToolCall())

		started := time.Now()
		timeouts := StreamPreflightTimeouts{InactivityTimeoutMs: 10, ToolCallIdleTimeoutMs: 20_000}
		usage, err := ProcessStreamEvents(c, w, rec, nil, nil, stream, env, started, nil, timeouts)
		require.ErrorIs(t, err, ErrStreamPostCommitStalled)
		assert.Nil(t, usage)
		assert.Equal(t, 20*time.Second, time.Since(started))
		assert.Contains(t, rec.Body.String(), ": keepalive")
		assert.Contains(t, rec.Body.String(), "event: error")
	})
}

func TestCommittedClaudeStreamRestoresRegularIdleBudgetAfterToolCompletion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const pending = "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"name\":\"clock\",\"input\":{}}}\n\n"
		const completed = "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"
		rec := httptest.NewRecorder()
		c, _ := httpbridge.TestContext(rec)
		env := &config.EnvConfig{}
		stream := NewStreamContext(env)
		events := make(chan string, 2)
		events <- pending
		go func() {
			time.Sleep(12 * time.Millisecond)
			events <- completed
		}()

		started := time.Now()
		timeouts := StreamPreflightTimeouts{InactivityTimeoutMs: 10, ToolCallIdleTimeoutMs: 25}
		_, err := ProcessStreamEvents(c, httpbridge.Writer(c), rec, events, nil, stream, env, started, nil, timeouts)
		require.ErrorIs(t, err, ErrStreamPostCommitStalled)
		assert.Equal(t, 22*time.Millisecond, time.Since(started))
		assert.False(t, stream.ToolCallTracker.HasPendingToolCall())
		assert.Contains(t, rec.Body.String(), completed)
	})
}

func TestHandleClaudeStreamLeavesQuotaErrorForFailover(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(rec)
	stream := "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"insufficient_balance\",\"message\":\"Insufficient balance. Quota resets at 2035-01-02T03:04:05Z\"}}\n\n"
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(stream)),
	}
	usage, err := HandleStreamResponse(c, resp, &providers.ClaudeProvider{}, &config.EnvConfig{}, time.Now(),
		&config.UpstreamConfig{}, nil, "fixture-model", StreamPreflightTimeouts{})
	var rejected *ErrBlacklistKey
	require.True(t, errors.As(err, &rejected), "got %v", err)
	assert.Equal(t, "insufficient_balance", rejected.Reason)
	assert.Equal(t, "2035-01-02T03:04:05Z", rejected.RecoverAt)
	assert.Nil(t, usage)
	assert.False(t, httpbridge.Writer(c).Written())
	assert.Empty(t, rec.Body.String())
}
