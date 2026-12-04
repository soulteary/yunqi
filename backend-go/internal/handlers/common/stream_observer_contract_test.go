package common

import (
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStreamObserverPersistsSeparateStreamAndToolIdleTimes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const key, requestID = "fixture-metrics", "fixture-request"
		c, _ := httpbridge.TestContext(httptest.NewRecorder())
		store := metrics.NewChannelLogStore()
		store.Record(key, &metrics.ChannelLog{RequestID: requestID})
		StartStreamTimeoutObservation(c, store, key, requestID, time.Time{})
		observer := GetStreamTimeoutObserver(c)
		require.NotNil(t, observer)

		time.Sleep(5 * time.Millisecond)
		require.NoError(t, MarkStreamActivity(c))
		assert.False(t, observer.HasFirstContent())

		time.Sleep(7 * time.Millisecond)
		require.NoError(t, MarkStreamFirstContent(c))
		time.Sleep(18 * time.Millisecond)
		require.NoError(t, MarkStreamToolCallActivity(c))
		time.Sleep(20 * time.Millisecond)
		require.NoError(t, MarkStreamToolCallActivity(c))
		time.Sleep(11 * time.Millisecond)
		require.NoError(t, MarkStreamToolCallComplete(c))
		time.Sleep(12 * time.Millisecond)
		require.NoError(t, MarkStreamActivity(c))
		time.Sleep(57 * time.Millisecond)
		require.NoError(t, FinishStreamTimeoutObservation(c))

		logs := store.Get(key)
		require.Len(t, logs, 1)
		assert.EqualValues(t, 12, logs[0].FirstContentLatencyMs)
		assert.EqualValues(t, 57, logs[0].MaxStreamIdleMs)
		assert.EqualValues(t, 20, logs[0].MaxToolCallIdleMs)
		assert.True(t, observer.SawToolCall())
	})
}

func TestStreamObserverRecordsPendingToolIdleOnExit(t *testing.T) {
	const key, requestID = "fixture-pending", "fixture-request"
	start := time.Unix(100, 0)
	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	store := metrics.NewChannelLogStore()
	store.Record(key, &metrics.ChannelLog{RequestID: requestID})
	StartStreamTimeoutObservation(c, store, key, requestID, start)
	observer := GetStreamTimeoutObserver(c)
	require.NotNil(t, observer)

	observer.MarkToolCallActivity(start.Add(10 * time.Millisecond))
	observer.MarkStreamActivity(start.Add(25 * time.Millisecond))
	observer.Finish(start.Add(100 * time.Millisecond))
	logs := store.Get(key)
	require.Len(t, logs, 1)
	assert.EqualValues(t, 10, logs[0].FirstContentLatencyMs)
	assert.EqualValues(t, 75, logs[0].MaxStreamIdleMs)
	assert.EqualValues(t, 90, logs[0].MaxToolCallIdleMs)
}
