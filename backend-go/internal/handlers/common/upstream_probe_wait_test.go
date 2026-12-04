package common

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWaitForHalfOpenProbeReportsMissingManagerAndRecoveredBreaker(t *testing.T) {
	const endpoint, key, service = "https://example.test", "fixture-key", "claude"

	acquired, state := waitForHalfOpenProbe(context.Background(), nil, endpoint, key, service)
	assert.False(t, acquired)
	assert.Equal(t, metrics.CircuitStateOpen, state)

	synctest.Test(t, func(t *testing.T) {
		mm := metrics.NewMetricsManager()
		defer mm.Stop()
		acquired, state := waitForHalfOpenProbe(context.Background(), mm, endpoint, key, service)
		assert.False(t, acquired)
		assert.Equal(t, metrics.CircuitStateClosed, state)
	})
}

func TestWaitForHalfOpenProbeAcquiresReleasedSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const endpoint, key, service = "https://example.test", "fixture-key", "claude"
		mm := metrics.NewMetricsManager()
		defer mm.Stop()
		mm.MoveKeyToHalfOpen(endpoint, key, service)
		require.True(t, mm.TryAcquireProbe(endpoint, key, service))
		go func() {
			time.Sleep(2 * halfOpenProbePollInterval)
			mm.ReleaseProbe(endpoint, key, service)
		}()

		acquired, state := waitForHalfOpenProbe(context.Background(), mm, endpoint, key, service)
		assert.True(t, acquired)
		assert.Equal(t, metrics.CircuitStateHalfOpen, state)
		assert.False(t, mm.TryAcquireProbe(endpoint, key, service), "acquired probe must remain reserved")
		mm.ReleaseProbe(endpoint, key, service)
	})
}

func TestWaitForHalfOpenProbeDoesNotTakeOccupiedSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const endpoint, key, service = "https://example.test", "fixture-key", "claude"
		mm := metrics.NewMetricsManager()
		defer mm.Stop()
		mm.MoveKeyToHalfOpen(endpoint, key, service)
		require.True(t, mm.TryAcquireProbe(endpoint, key, service))
		defer mm.ReleaseProbe(endpoint, key, service)

		start := time.Now()
		acquired, state := waitForHalfOpenProbe(context.Background(), mm, endpoint, key, service)
		assert.False(t, acquired)
		assert.Equal(t, metrics.CircuitStateHalfOpen, state)
		assert.Equal(t, halfOpenProbeWaitTimeout, time.Since(start))

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		start = time.Now()
		acquired, state = waitForHalfOpenProbe(ctx, mm, endpoint, key, service)
		assert.False(t, acquired)
		assert.Equal(t, metrics.CircuitStateHalfOpen, state)
		assert.Zero(t, time.Since(start))
		assert.False(t, mm.TryAcquireProbe(endpoint, key, service), "waiting caller must leave the prior reservation intact")
	})
}
