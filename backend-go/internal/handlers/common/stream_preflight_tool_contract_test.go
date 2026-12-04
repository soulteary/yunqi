package common

import (
	"fmt"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClaudePreflightRejectsIncompleteToolBeforeCommit(t *testing.T) {
	const malformed = "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"name\":\"Read\",\"input\":{}}}\n\n"
	const completed = "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"
	events := make(chan string, 2)
	events <- malformed
	events <- completed
	close(events)
	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	StartStreamTimeoutObservation(c, metrics.NewChannelLogStore(), "fixture", "request", time.Now())
	observer := GetStreamTimeoutObserver(c)
	result := PreflightStreamEvents(events, nil, StreamPreflightTimeouts{}, observer)
	assert.True(t, result.IsEmpty)
	assert.True(t, result.MalformedToolCall)
	assert.Equal(t, "Read", result.MalformedToolCallName)
	assert.Contains(t, result.Diagnostic, "malformed tool call")
	assert.Equal(t, []string{malformed, completed}, result.BufferedEvents)
	assert.False(t, observer.HasFirstContent())
}

func TestClaudePreflightMarksOnlyDeliverableContentAndTimesIdleFromActivity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _ := httpbridge.TestContext(httptest.NewRecorder())
		started := time.Now()
		StartStreamTimeoutObservation(c, metrics.NewChannelLogStore(), "fixture", "request", started)
		observer := GetStreamTimeoutObserver(c)
		require.NotNil(t, observer)
		events := make(chan string, 3)
		events <- "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"input_tokens\":1}}\n\n"
		go func() {
			time.Sleep(7 * time.Millisecond)
			events <- streamPreflightFixtureEvent("content_block_delta", `"index":0,"delta":{"type":"text_delta","text":"hi"}`)
			time.Sleep(3 * time.Millisecond)
			events <- "event: ping\ndata: {\"type\":\"ping\"}\n\n"
		}()
		result := PreflightStreamEvents(events, nil, StreamPreflightTimeouts{FirstContentTimeoutMs: 30, InactivityTimeoutMs: 10}, observer)
		assert.True(t, result.HasError)
		assert.ErrorIs(t, result.Error, ErrStreamStalled)
		assert.Equal(t, int64(7), observer.FirstContentMs())
		assert.Equal(t, 20*time.Millisecond, time.Since(started))
		assert.Len(t, result.BufferedEvents, 3)
	})
}

func TestClaudePreflightAcceptsCompleteToolAndNonTextSemanticBlocks(t *testing.T) {
	const toolStart = `"index":0,"content_block":{"type":"tool_use","name":"fixture_clock","input":{}}`
	const toolResult = `"index":0,"content_block":{"type":"tool_result","content":"fixture result"}`
	for _, tc := range []struct {
		name, start string
		stopTool    bool
		idle        int
	}{
		{name: "tool closes before source EOF", start: toolStart, stopTool: true, idle: 50},
		{name: "nontext tool result", start: toolResult, idle: 50},
		{name: "nontext tool result without idle window", start: toolResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := httpbridge.TestContext(httptest.NewRecorder())
			StartStreamTimeoutObservation(c, metrics.NewChannelLogStore(), "fixture", "request", time.Now())
			observer := GetStreamTimeoutObserver(c)
			events := make(chan string, 2)
			events <- streamPreflightFixtureEvent("content_block_start", tc.start)
			if tc.stopTool {
				events <- streamPreflightFixtureEvent("content_block_stop", `"index":0`)
			}
			close(events)
			result := PreflightStreamEvents(events, nil, StreamPreflightTimeouts{FirstContentTimeoutMs: 1000, InactivityTimeoutMs: tc.idle}, observer)
			assert.False(t, result.IsEmpty)
			assert.NoError(t, result.Error)
			assert.True(t, observer.HasFirstContent())
		})
	}
}

func streamPreflightFixtureEvent(eventType, fields string) string {
	return fmt.Sprintf("event: %s\ndata: {\"type\":%q,%s}\n\n", eventType, eventType, fields)
}
