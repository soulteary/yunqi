package entrylease

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/requestscope"
	"github.com/stretchr/testify/require"
)

func TestSharedEntryLeaseContextKeepsAdmissionUntilBoundWorkCompletes(t *testing.T) {
	clients := isolatedRedis(t)
	manager := newManager(clients(), "context-lifecycle", 5*time.Second)
	observer := newManager(clients(), "context-lifecycle", 5*time.Second)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	t.Cleanup(func() { require.NoError(t, observer.Close()) })

	parent := t.Context()
	ctx, done, retry, err := manager.AcquireContext(parent, "fixture-principal", 1, 0)
	require.NoError(t, err)
	require.Zero(t, retry)
	require.Nil(t, FromContext(parent))
	require.NotNil(t, FromContext(ctx))
	upstream, binding, err := requestscope.Bind(ctx)
	require.NoError(t, err)
	t.Cleanup(binding.Close)

	done()
	require.NoError(t, upstream.Err())
	blockedCtx, release, retry, err := observer.AcquireContext(parent, "fixture-principal", 1, 0)
	require.ErrorIs(t, err, ErrConcurrency)
	require.Equal(t, parent, blockedCtx)
	require.Nil(t, release)
	require.Positive(t, retry)

	binding.Close()
	next, _, err := observer.Acquire(parent, "fixture-principal", 1, 0)
	require.NoError(t, err)
	next.ParentDone()
}

func TestSharedEntryLeaseWatchdogCannotReviveExpiredRoutingBinding(t *testing.T) {
	managers := routingManagers(t, 5*time.Second)
	parent := t.Context()
	ctx, done, retry, err := managers[0].AcquireWindowContext(parent, "fixture-route", 1, 0, 2*time.Second)
	require.NoError(t, err)
	require.Zero(t, retry)
	t.Cleanup(done)
	lease := FromContext(ctx)
	require.NotNil(t, lease)

	_, err = lease.StrictBinding(ctx, "fixture-channel", time.Second)
	require.ErrorIs(t, err, ErrUnavailable)
	_, err = lease.StrictBinding(ctx, strings.Repeat("a", 1025), 10*time.Second)
	require.ErrorIs(t, err, ErrUnavailable)
	winner, err := lease.StrictBinding(ctx, "fixture-channel", 10*time.Second)
	require.NoError(t, err)
	require.Equal(t, "fixture-channel", winner)

	require.False(t, lease.refreshDeadline(time.Now().Add(-time.Millisecond)))
	require.ErrorIs(t, lease.Cause(), ErrLeaseLost)
	require.False(t, lease.refreshDeadline(time.Now().Add(time.Second)))
	_, err = lease.StrictBinding(ctx, "different-channel", 10*time.Second)
	require.ErrorIs(t, err, ErrLeaseLost)

	newCtx, release, _, err := managers[1].AcquireWindowContext(parent, "fixture-route", 1, 0, 2*time.Second)
	require.NoError(t, err)
	t.Cleanup(release)
	winner, err = FromContext(newCtx).StrictBinding(newCtx, "different-channel", 10*time.Second)
	require.NoError(t, err)
	require.Equal(t, "fixture-channel", winner)
}

func TestSharedEntryRejectsInvalidOrClosedAdmissionBeforeReturningAContext(t *testing.T) {
	clients := isolatedRedis(t)
	manager := newManager(clients(), "context-validation", 5*time.Second)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	parent := context.Background()
	for _, scenario := range []struct {
		principal     string
		maxConcurrent int
		window        time.Duration
	}{
		{"", 1, time.Second},
		{strings.Repeat("a", 257), 1, time.Second},
		{"fixture", -1, time.Second},
		{"fixture", 1, time.Millisecond},
		{"fixture", 1, 25 * time.Hour},
	} {
		child, release, retry, err := manager.AcquireWindowContext(parent, scenario.principal, scenario.maxConcurrent, 0, scenario.window)
		require.ErrorIs(t, err, ErrUnavailable)
		require.Equal(t, parent, child)
		require.Nil(t, release)
		require.Zero(t, retry)
	}
	require.NoError(t, manager.Close())
	lease, retry, err := manager.Acquire(parent, "fixture", 1, 0)
	require.ErrorIs(t, err, ErrUnavailable)
	require.Nil(t, lease)
	require.Zero(t, retry)
}
