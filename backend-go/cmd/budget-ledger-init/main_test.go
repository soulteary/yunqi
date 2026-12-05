package main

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
	"github.com/stretchr/testify/require"
)

func TestBudgetLedgerInitCreatesEpochAndSchemaMarkers(t *testing.T) {
	client, address := commandRedis(t)
	t.Setenv("BUDGET_REDIS_NAMESPACE", "")
	t.Setenv("BUDGET_REDIS_EPOCH", "test-epoch")
	t.Setenv("BUDGET_REDIS_URL", address)
	t.Setenv("YUNQI_OUTBOUND_BLOCK_PRIVATE", "")
	t.Setenv("YUNQI_OUTBOUND_ALLOWED_HOSTS", "")
	t.Setenv("YUNQI_OUTBOUND_ALLOWED_PORTS", "")

	output := commandOutput(t, main)
	require.NotEmpty(t, strings.TrimSpace(output))
	const prefix = "yunqi:budget:{ledger}:"
	epoch, err := client.Get(t.Context(), prefix+"epoch").Result()
	require.NoError(t, err)
	require.Equal(t, "test-epoch", epoch)
	for _, name := range []string{"registry", "requests"} {
		schema, err := client.HGet(t.Context(), prefix+name, "schema").Result()
		require.NoError(t, err)
		require.Equal(t, "1", schema, name)
	}
}

// Redis has no TCP listener. The relay keeps sole ownership of the test port
// and forwards only to the Unix socket created in this test's directory.
func commandRedis(t *testing.T) (*redis.Client, string) {
	t.Helper()
	binary := os.Getenv("YUNQI_TEST_REDIS_SERVER")
	if binary == "" {
		var err error
		binary, err = exec.LookPath("redis-server")
		if err != nil {
			t.Skip("set YUNQI_TEST_REDIS_SERVER for isolated Redis integration tests")
		}
	}
	dir, err := os.MkdirTemp("", "yq-cmd-")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.RemoveAll(dir)) })
	socket := filepath.Join(dir, "redis.sock")
	ctx, cancel := context.WithCancel(t.Context())
	command := exec.CommandContext(ctx, binary, "--port", "0", "--unixsocket", socket, "--unixsocketperm", "700", "--save", "", "--appendonly", "no", "--dir", dir)
	if err := command.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = command.Wait() })
	client := redis.NewClient(&redis.Options{Network: "unix", Addr: socket, DialTimeout: 100 * time.Millisecond, MaxRetries: -1, DisableIdentity: true})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	require.Eventually(t, func() bool { return client.Ping(ctx).Err() == nil }, 5*time.Second, 15*time.Millisecond)

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	relayCtx, stopRelay := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go relayCommandRedis(relayCtx, listener, socket, stopped)
	t.Cleanup(func() {
		stopRelay()
		_ = listener.Close()
		<-stopped
	})
	return client, "redis://" + listener.Addr().String() + "/0"
}

func relayCommandRedis(ctx context.Context, listener net.Listener, socket string, stopped chan<- struct{}) {
	defer close(stopped)
	var workers sync.WaitGroup
	defer workers.Wait()
	for {
		front, err := listener.Accept()
		if err != nil {
			return
		}
		workers.Go(func() {
			defer front.Close()
			back, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
			if err != nil {
				return
			}
			defer back.Close()
			stop := context.AfterFunc(ctx, func() { _ = front.Close(); _ = back.Close() })
			defer stop()
			done := make(chan struct{})
			go func() {
				_, _ = io.Copy(back, front)
				_ = back.Close()
				close(done)
			}()
			_, _ = io.Copy(front, back)
			_ = front.Close()
			<-done
		})
	}
}

func commandOutput(t *testing.T, run func()) string {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "stdout")
	require.NoError(t, err)
	defer file.Close()
	original := os.Stdout
	defer func() { os.Stdout = original }()
	os.Stdout = file
	run()
	_, err = file.Seek(0, io.SeekStart)
	require.NoError(t, err)
	output, err := io.ReadAll(file)
	require.NoError(t, err)
	return string(output)
}
