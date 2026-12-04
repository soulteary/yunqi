package session

import (
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/soulteary/yunqi/internal/entrylease"
	"github.com/soulteary/yunqi/internal/requestscope"
	"github.com/soulteary/yunqi/internal/routingref"
	"github.com/stretchr/testify/require"
)

func TestRedisStrictSessionSharesBindingAndCancelsOnRealmLoss(t *testing.T) {
	endpoint, client := newStrictSessionRedis(t)
	const namespace = "strict-session-fixture"
	epoch := strings.Repeat("a1", 32)
	epochKey := namespace + ":{routing}:epoch"
	require.NoError(t, client.Set(t.Context(), epochKey, epoch, 0).Err())
	sharedA, err := entrylease.NewRouting(endpoint, namespace, epoch, 5*time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sharedA.Close()) })
	sharedB, err := entrylease.NewRouting(endpoint, namespace, epoch, 5*time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sharedB.Close()) })
	nodeA, nodeB := NewTraceAffinityManagerWithTTL(time.Minute), NewTraceAffinityManagerWithTTL(time.Minute)
	t.Cleanup(nodeA.Stop)
	t.Cleanup(nodeB.Stop)
	nodeA.SetSharedStrict(sharedA)
	nodeB.SetSharedStrict(sharedB)

	first, err := nodeA.AcquireStrict("same-session")
	require.NoError(t, err)
	t.Cleanup(first.Release)
	_, bound := first.Route()
	require.False(t, bound)
	want := routingref.RouteRef{Kind: "responses", ChannelUID: "fixture-primary", Index: 2}
	route, err := first.Bind(want)
	require.NoError(t, err)
	require.Equal(t, want, route)
	second, err := nodeB.AcquireStrict("same-session")
	require.NoError(t, err)
	t.Cleanup(second.Release)
	route, bound = second.Route()
	require.True(t, bound)
	require.Equal(t, want, route)
	route, err = second.Bind(routingref.RouteRef{Kind: "responses", ChannelUID: "fixture-alternate", Index: 3})
	require.NoError(t, err)
	require.Equal(t, want, route)

	// The proxy's upstream work uses the lease installed by StrictLease.Context.
	request := first.Context(t.Context())
	require.NotNil(t, entrylease.FromContext(request))
	upstream, lifetime, err := requestscope.Bind(request)
	require.NoError(t, err)
	defer lifetime.Close()
	require.NoError(t, client.Del(t.Context(), epochKey).Err())
	_, err = first.Bind(want)
	require.ErrorIs(t, err, ErrStrictSessionUnavailable)
	select {
	case <-upstream.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("realm loss did not cancel bound upstream work")
	}
	require.ErrorIs(t, requestscope.Cause(upstream), entrylease.ErrLeaseLost)
	_, err = nodeB.AcquireStrict("same-session")
	require.ErrorIs(t, err, ErrStrictSessionUnavailable)
	require.Zero(t, client.Exists(t.Context(), epochKey).Val())
}

func TestRedisStrictSessionRejectsInvalidStoredBindingAndUnavailableLease(t *testing.T) {
	endpoint, client := newStrictSessionRedis(t)
	const namespace = "strict-session-malformed-fixture"
	epoch := strings.Repeat("b2", 32)
	require.NoError(t, client.Set(t.Context(), namespace+":{routing}:epoch", epoch, 0).Err())
	shared, err := entrylease.NewRouting(endpoint, namespace, epoch, 5*time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, shared.Close()) })
	node := NewTraceAffinityManagerWithTTL(time.Minute)
	t.Cleanup(node.Stop)
	node.SetSharedStrict(shared)

	seed := func(key, value string) {
		t.Helper()
		lease, _, err := shared.Acquire(t.Context(), "strict:"+key, 0, 0)
		require.NoError(t, err)
		defer lease.ParentDone()
		got, err := lease.StrictBinding(t.Context(), value, time.Minute)
		require.NoError(t, err)
		require.Equal(t, value, got)
	}
	seed("unreadable", `not JSON`)
	_, err = node.AcquireStrict("unreadable")
	require.ErrorIs(t, err, ErrStrictSessionUnavailable)
	seed("incomplete", `{"kind":"responses"}`)
	_, err = node.AcquireStrict("incomplete")
	require.ErrorIs(t, err, ErrStrictSessionUnavailable)

	pending, err := node.AcquireStrict("pending")
	require.NoError(t, err)
	t.Cleanup(pending.Release)
	seed("pending", `{"channelUid":"incomplete"}`)
	_, err = pending.Bind(routingref.RouteRef{Kind: "responses", ChannelUID: "fixture-correct-route"})
	require.ErrorIs(t, err, ErrStrictSessionUnavailable)

	// A route TTL shorter than the shared lease is invalid even with Redis up.
	short := NewTraceAffinityManagerWithTTL(time.Second)
	t.Cleanup(short.Stop)
	short.SetSharedStrict(shared)
	_, err = short.AcquireStrict("short-ttl")
	require.ErrorIs(t, err, ErrStrictSessionUnavailable)
}

// The held TCP listener proxies only to the Redis process's private socket. No
// free-port handoff or environment-provided Redis URL can redirect this fixture.
func newStrictSessionRedis(t *testing.T) (string, *redis.Client) {
	t.Helper()
	binary := os.Getenv("YUNQI_TEST_REDIS_SERVER")
	if binary == "" {
		var err error
		binary, err = exec.LookPath("redis-server")
		if err != nil {
			t.Skip("Redis executable unavailable; set YUNQI_TEST_REDIS_SERVER for isolated integration tests")
		}
	}
	directory, err := os.MkdirTemp("/tmp", "yq-aff-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	socket := filepath.Join(directory, "redis.sock")
	ctx, stop := context.WithCancel(context.Background())
	command := exec.CommandContext(ctx, binary, "--port", "0", "--unixsocket", socket, "--unixsocketperm", "700", "--save", "", "--appendonly", "no", "--daemonize", "no", "--dir", directory)
	if err := command.Start(); err != nil {
		stop()
		t.Fatal(err)
	}
	client := redis.NewClient(&redis.Options{Network: "unix", Addr: socket, DialTimeout: 100 * time.Millisecond, MaxRetries: -1, DisableIdentity: true})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = client.Close()
		stop()
		_ = command.Wait()
		t.Fatal(err)
	}
	done := make(chan struct{})
	var streams sync.WaitGroup
	go func() {
		defer close(done)
		for {
			incoming, err := listener.Accept()
			if err != nil {
				return
			}
			streams.Go(func() {
				defer incoming.Close()
				outgoing, err := net.DialTimeout("unix", socket, time.Second)
				if err != nil {
					return
				}
				defer outgoing.Close()
				written := make(chan struct{})
				go func() { _, _ = io.Copy(outgoing, incoming); _ = outgoing.Close(); close(written) }()
				_, _ = io.Copy(incoming, outgoing)
				_ = incoming.Close()
				<-written
			})
		}
	}()
	t.Cleanup(func() {
		_ = client.Close()
		_ = listener.Close()
		<-done
		stop()
		_ = command.Wait()
		streams.Wait()
	})
	require.Eventually(t, func() bool { return client.Ping(t.Context()).Err() == nil }, 3*time.Second, 10*time.Millisecond)
	return "redis://" + listener.Addr().String(), client
}
