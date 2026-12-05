package redisconn

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestRedisTransportUsesBoundedPlaintextAndVerifiedTLS(t *testing.T) {
	t.Setenv("YUNQI_OUTBOUND_BLOCK_PRIVATE", "")
	t.Setenv("YUNQI_OUTBOUND_ALLOWED_HOSTS", "")
	t.Setenv("YUNQI_OUTBOUND_ALLOWED_PORTS", "")
	for _, test := range []struct {
		name, scheme string
		tls, trust   bool
	}{
		{name: "plain loopback", scheme: "redis"},
		{name: "verified loopback TLS", scheme: "rediss", tls: true, trust: true},
		{name: "reject untrusted loopback TLS", scheme: "rediss", tls: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer listener.Close()
			var serving net.Listener = listener
			var roots *x509.CertPool
			if test.tls {
				fixture := httptest.NewTLSServer(http.NotFoundHandler())
				roots = x509.NewCertPool()
				if test.trust {
					roots.AddCert(fixture.Certificate())
				}
				serving = tls.NewListener(listener, fixture.TLS.Clone())
				fixture.Close()
			}
			done := make(chan error, 1)
			go func() {
				conn, err := serving.Accept()
				if err != nil {
					done <- err
					return
				}
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
				done <- expectRedisPing(conn)
			}()
			client, err := New(test.scheme + "://" + listener.Addr().String())
			require.NoError(t, err)
			defer client.Close()
			options := client.Options()
			require.Equal(t, 2*time.Second, options.DialTimeout)
			require.Equal(t, 2*time.Second, options.ReadTimeout)
			require.Equal(t, 2*time.Second, options.WriteTimeout)
			require.Equal(t, 16, options.PoolSize)
			if test.tls {
				require.Equal(t, uint16(tls.VersionTLS12), options.TLSConfig.MinVersion)
				options.TLSConfig.RootCAs = roots
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			pingErr := client.Ping(ctx).Err()
			serverErr := <-done
			if test.tls && !test.trust {
				require.ErrorContains(t, pingErr, "certificate")
				require.Error(t, serverErr)
				return
			}
			require.NoError(t, pingErr)
			require.NoError(t, serverErr)
		})
	}
}

func TestRedisPipelinePolicyBlocksOperationBeforeCallingTransport(t *testing.T) {
	t.Setenv("YUNQI_OUTBOUND_BLOCK_PRIVATE", "")
	t.Setenv("YUNQI_OUTBOUND_ALLOWED_HOSTS", "")
	t.Setenv("YUNQI_OUTBOUND_ALLOWED_PORTS", "")
	called := 0
	hook := &policyHook{network: "tcp", address: "127.0.0.1:6379"}
	call := hook.ProcessPipelineHook(func(context.Context, []redis.Cmder) error { called++; return nil })
	require.NoError(t, call(t.Context(), []redis.Cmder{redis.NewStatusCmd(t.Context(), "ping")}))
	t.Setenv("YUNQI_OUTBOUND_BLOCK_PRIVATE", "true")
	require.Error(t, call(t.Context(), nil))
	require.Equal(t, 1, called)
	invalid, err := New("redis://fixture-user:fixture-password@127.0.0.1:1/not-a-database")
	require.ErrorIs(t, err, ErrConfiguration)
	require.Nil(t, invalid)
	require.NotContains(t, err.Error(), "fixture-password")
}

func expectRedisPing(conn net.Conn) error {
	reader := bufio.NewReader(conn)
	for {
		var count int
		if _, err := fmt.Fscanf(reader, "*%d\r\n", &count); err != nil {
			return err
		}
		var command string
		for i := 0; i < count; i++ {
			var length int
			if _, err := fmt.Fscanf(reader, "$%d\r\n", &length); err != nil {
				return err
			}
			arg := make([]byte, length+2)
			if _, err := io.ReadFull(reader, arg); err != nil {
				return err
			}
			if i == 0 {
				command = strings.ToLower(string(arg[:length]))
			}
		}
		if command == "ping" {
			_, err := io.WriteString(conn, "+PONG\r\n")
			return err
		}
		if command != "hello" && command != "client" {
			return fmt.Errorf("unexpected loopback Redis command %q", command)
		}
		if _, err := io.WriteString(conn, "-ERR unknown command\r\n"); err != nil {
			return err
		}
	}
}
