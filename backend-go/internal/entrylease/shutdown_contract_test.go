package entrylease

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/requestscope"
	"github.com/stretchr/testify/require"
)

func TestEntryLeaseShutdownCancelsAllBoundRequestsBeforeWaiting(t *testing.T) {
	clients := isolatedRedis(t)
	manager := newManager(clients(), "shutdown-fixture", 5*time.Second)
	observer := newManager(clients(), "shutdown-fixture", 5*time.Second)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	t.Cleanup(func() { require.NoError(t, observer.Close()) })
	parent := t.Context()
	keys := []string{"fixture-first", "fixture-second"}
	bound := make([]context.Context, 0, len(keys))
	bindings := make([]*requestscope.Binding, 0, len(keys))
	for _, key := range keys {
		ctx, _, _, err := manager.AcquireContext(parent, key, 1, 0)
		require.NoError(t, err)
		upstream, binding, err := requestscope.Bind(ctx)
		require.NoError(t, err)
		t.Cleanup(binding.Close)
		bound = append(bound, upstream)
		bindings = append(bindings, binding)
	}

	closing := make(chan error, 1)
	go func() { closing <- manager.Close() }()
	for _, upstream := range bound {
		select {
		case <-upstream.Done():
			require.ErrorIs(t, context.Cause(upstream), ErrLeaseLost)
		case <-time.After(time.Second):
			t.Fatal("shutdown did not cancel all active work before waiting")
		}
	}
	for _, binding := range bindings {
		binding.Close()
	}
	require.NoError(t, <-closing)
	require.NoError(t, manager.Close())

	for _, key := range keys {
		lease, _, err := observer.Acquire(parent, key, 1, 0)
		require.NoError(t, err)
		lease.ParentDone()
	}
}

func TestEntryLeaseConstructorRejectsInvalidRoutingEpochsAndDefaultsNamespace(t *testing.T) {
	const unusedLocalAddress = "redis://127.0.0.1:1"
	manager, err := New(unusedLocalAddress, "", 5*time.Second)
	require.NoError(t, err)
	require.Equal(t, "yunqi", manager.namespace)
	require.NoError(t, manager.Close())

	manager, err = NewRouting(unusedLocalAddress, "fixture", "not-an-epoch", 5*time.Second)
	require.ErrorIs(t, err, ErrUnavailable)
	require.Nil(t, manager)
	manager, err = NewRouting(unusedLocalAddress, "", "00", 5*time.Second)
	require.ErrorIs(t, err, ErrUnavailable)
	require.Nil(t, manager)
}

func TestEntryLeaseRoutingRequiresAReachablePreinitializedBackend(t *testing.T) {
	epoch := strings.Repeat("b", 64)
	manager, err := NewRouting("http://127.0.0.1:1", "fixture", epoch, 5*time.Second)
	require.ErrorIs(t, err, ErrUnavailable)
	require.Nil(t, manager)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	accepted := make(chan struct{})
	go func() {
		defer close(accepted)
		conn, err := listener.Accept()
		if err == nil {
			_ = conn.Close()
		}
	}()
	manager, err = NewRouting("redis://"+listener.Addr().String(), "fixture", epoch, 5*time.Second)
	require.ErrorIs(t, err, ErrUnavailable)
	require.Nil(t, manager)
	_ = listener.Close()
	<-accepted
}
