package identitysession

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestStoreRejectsInvalidOrUninitializedOperations(t *testing.T) {
	const address = "redis://127.0.0.1:1"
	_, err := New(address, "bad namespace")
	require.ErrorIs(t, err, ErrUnavailable)
	_, err = New("https://example.test", "test")
	require.ErrorIs(t, err, ErrUnavailable)

	store, err := New(address, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	require.Equal(t, "yunqi", store.namespace)
	ctx := context.Background()
	hash := strings.Repeat("ab", 32)
	_, err = store.Prepare(ctx, "malformed", true)
	require.ErrorIs(t, err, ErrUnavailable)
	_, err = store.Prepare(ctx, "", false)
	require.ErrorIs(t, err, ErrUnavailable)
	for _, candidate := range []string{"malformed", hash} {
		revoked, err := store.IsRevoked(ctx, candidate)
		require.ErrorIs(t, err, ErrUnavailable)
		require.False(t, revoked)
		require.ErrorIs(t, store.Revoke(ctx, candidate, 0), ErrUnavailable)
	}
	require.ErrorIs(t, store.Revoke(ctx, hash, -1), ErrUnavailable)
	require.ErrorIs(t, store.Sync(ctx, nil), ErrUnavailable)
}

func startIdentityRedis(t *testing.T) string {
	t.Helper()
	binary := os.Getenv("YUNQI_TEST_REDIS_SERVER")
	if binary == "" {
		var err error
		binary, err = exec.LookPath("redis-server")
		if err != nil {
			t.Skip("Redis executable unavailable; set YUNQI_TEST_REDIS_SERVER for isolated integration test")
		}
	}
	dir, err := os.MkdirTemp("/tmp", "yqr-identity-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "redis.sock")
	ctx, cancel := context.WithCancel(context.Background())
	command := exec.CommandContext(ctx, binary, "--port", "0", "--unixsocket", socket, "--unixsocketperm", "700", "--save", "", "--appendonly", "no", "--daemonize", "no", "--dir", dir)
	command.Stdout, command.Stderr = io.Discard, io.Discard
	if err := command.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = command.Wait() })
	return socket
}

func testIdentityStore(t *testing.T, socket, namespace string) *Store {
	t.Helper()
	client := redis.NewClient(&redis.Options{
		Network: "unix", Addr: socket, DialTimeout: 100 * time.Millisecond,
		ContextTimeoutEnabled: true, MaxRetries: -1, DisableIdentity: true,
	})
	store := &Store{client: client, namespace: namespace, syncGate: make(chan struct{}, 1)}
	store.epoch.Store("")
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	return store
}

func TestSharedRevocationOnlyAddsOrExtendsExistingRecords(t *testing.T) {
	ctx := context.Background()
	socket := startIdentityRedis(t)
	writer := testIdentityStore(t, socket, "realm")
	reader := testIdentityStore(t, socket, "realm")
	other := testIdentityStore(t, socket, "other")
	require.Eventually(t, func() bool { return writer.client.Ping(ctx).Err() == nil }, 3*time.Second, 20*time.Millisecond)

	epoch, err := writer.Prepare(ctx, "", true)
	require.NoError(t, err)
	require.Len(t, epoch, 64)
	joined, err := reader.Prepare(ctx, strings.ToUpper(epoch), false)
	require.NoError(t, err)
	require.Equal(t, epoch, joined)
	_, err = reader.Prepare(ctx, strings.Repeat("ed", 32), false)
	require.ErrorIs(t, err, ErrUnavailable)
	joined, err = reader.Prepare(ctx, "", false)
	require.NoError(t, err)
	require.Equal(t, epoch, joined)
	_, err = other.Prepare(ctx, epoch, false)
	require.ErrorIs(t, err, ErrUnavailable)
	_, err = other.Prepare(ctx, "", true)
	require.NoError(t, err)

	session := strings.Repeat("ab", 32)
	old := strings.Repeat("cd", 32)
	imported := strings.Repeat("ed", 32)
	assertRevoked := func(store *Store, hash string, want bool) {
		t.Helper()
		got, err := store.IsRevoked(ctx, hash)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	assertRevoked(reader, session, false)
	now := time.Now()
	require.NoError(t, writer.Revoke(ctx, session, now.Add(30*time.Minute).Unix()))
	assertRevoked(reader, strings.ToUpper(session), true)
	assertRevoked(other, session, false)

	snapshot := []config.IdentitySessionRevocation{
		{Hash: session, ExpiresAt: now.Add(time.Minute).Unix()},
		{Hash: old, ExpiresAt: now.Add(-time.Minute).Unix()},
		{Hash: imported},
	}
	require.NoError(t, reader.Sync(ctx, snapshot))
	require.NoError(t, reader.Sync(ctx, snapshot))
	assertRevoked(writer, old, false)
	assertRevoked(writer, imported, true)
	initialTTL, err := writer.client.TTL(ctx, writer.key(session)).Result()
	require.NoError(t, err)
	require.Greater(t, initialTTL, 30*time.Minute)
	require.NoError(t, reader.Revoke(ctx, session, now.Add(time.Hour).Unix()))
	extended, err := writer.client.TTL(ctx, writer.key(session)).Result()
	require.NoError(t, err)
	require.Greater(t, extended, time.Hour)

	require.NoError(t, writer.Revoke(ctx, session, maxDateUnix+1))
	require.NoError(t, reader.Revoke(ctx, session, now.Add(time.Hour).Unix()))
	ttl, err := writer.client.TTL(ctx, writer.key(session)).Result()
	require.NoError(t, err)
	require.Equal(t, time.Duration(-1), ttl, "Redis reports permanent keys as TTL -1")
	assertRevoked(reader, session, true)

	require.ErrorIs(t, reader.Sync(ctx, []config.IdentitySessionRevocation{{Hash: "malformed"}}), ErrUnavailable)
	require.ErrorIs(t, reader.Sync(ctx, make([]config.IdentitySessionRevocation, 4097)), ErrUnavailable)
	assertRevoked(writer, session, true)
}
