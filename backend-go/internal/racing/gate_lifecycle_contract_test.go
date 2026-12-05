package racing

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRacingGateCancelsEveryOtherRegisteredParticipant(t *testing.T) {
	gate := NewGate()
	require.False(t, gate.Claimed())
	require.Equal(t, -1, gate.ClaimedBy())
	require.Zero(t, gate.Participants())

	const winner = 2
	participants := make(map[int]context.Context)
	for _, id := range []int{0, winner, 5} {
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		participants[id] = ctx
		gate.RegisterCancel(id, cancel)
	}
	require.Equal(t, 3, gate.Participants())
	require.True(t, gate.ClaimBy(winner))
	require.True(t, gate.Claimed())
	require.Equal(t, winner, gate.ClaimedBy())
	require.NoError(t, participants[winner].Err())
	require.ErrorIs(t, participants[0].Err(), context.Canceled)
	require.ErrorIs(t, participants[5].Err(), context.Canceled)
	require.False(t, gate.ClaimBy(0))
	require.Equal(t, winner, gate.ClaimedBy())
	require.NoError(t, participants[winner].Err())
}

func TestRacingGateCanCancelOtherParticipantsWithoutClaiming(t *testing.T) {
	gate := NewGate()
	first, cancelFirst := context.WithCancel(t.Context())
	second, cancelSecond := context.WithCancel(t.Context())
	t.Cleanup(cancelFirst)
	t.Cleanup(cancelSecond)
	gate.RegisterCancel(1, cancelFirst)
	gate.RegisterCancel(2, func() {
		require.Equal(t, 2, gate.Participants())
		cancelSecond()
	})
	gate.CancelExcept(1)
	require.NoError(t, first.Err())
	require.ErrorIs(t, second.Err(), context.Canceled)
	require.False(t, gate.Claimed())
	require.Equal(t, -1, gate.ClaimedBy())
}

func TestRacingSemaphoreUsesMinimumAndPublishedCapacity(t *testing.T) {
	minimum := NewSemaphore(0)
	require.True(t, minimum.TryAcquire())
	require.False(t, minimum.TryAcquire())
	minimum.Release()
	minimum.Release()
	require.True(t, minimum.TryAcquire())

	limit := MaxConcurrentShadows()
	require.Positive(t, limit)
	pool := NewSemaphore(limit)
	for range limit {
		require.True(t, pool.TryAcquire())
	}
	require.False(t, pool.TryAcquire())
	pool.Release()
	require.True(t, pool.TryAcquire())
	require.False(t, pool.TryAcquire())
}

func TestRacingThresholdClampsLatencySamplesAndNormalizesReasoningFloor(t *testing.T) {
	registry := NewRegistry()
	for range 25 {
		registry.Record(FamilyClaude, StageStreamFirstContent, 150)
	}
	require.Equal(t, 450, registry.ThresholdMs(FamilyClaude, StageStreamFirstContent, 450, 1200))
	require.Equal(t, 450, registry.ThresholdMs(FamilyClaude, StageStreamFirstContent, 450, 200))
	require.Zero(t, StreamFloorForReasoning(-4, "off"))
	require.Equal(t, 16_000, StreamFloorForReasoning(-4, "minimal"))
}
