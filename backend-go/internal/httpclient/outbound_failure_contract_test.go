package httpclient

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/dns/dnsmessage"
)

func TestRestrictedTCPPolicyRejectsInvalidConfigurationAndDestinations(t *testing.T) {
	for _, setting := range []string{"YUNQI_OUTBOUND_ALLOWED_HOSTS", "YUNQI_OUTBOUND_ALLOWED_PORTS", "YUNQI_OUTBOUND_BLOCK_PRIVATE", "YUNQI_OUTBOUND_PRIVATE_CIDRS"} {
		t.Setenv(setting, "")
	}
	for _, tc := range []struct{ address, setting, value, detail string }{
		{"127.0.0.1", "YUNQI_OUTBOUND_ALLOWED_HOSTS", "", "invalid outbound TCP address"},
		{"127.0.0.1:12345", "YUNQI_OUTBOUND_ALLOWED_PORTS", "fixture-invalid", "invalid outbound allowed port"},
		{"127.0.0.1:12345", "YUNQI_OUTBOUND_BLOCK_PRIVATE", "fixture-invalid", "invalid outbound private-address policy"},
		{"127.0.0.1:12345", "YUNQI_OUTBOUND_PRIVATE_CIDRS", "fixture-invalid", "invalid outbound private CIDR"},
		{"localhost:12345", "YUNQI_OUTBOUND_BLOCK_PRIVATE", "true", "private outbound address is not allowed"},
	} {
		t.Run(tc.detail, func(t *testing.T) {
			t.Setenv(tc.setting, tc.value)
			conn, err := DialOutboundTCPContext(t.Context(), "tcp", tc.address)
			if conn != nil {
				_ = conn.Close()
			}
			var egress *EgressError
			require.ErrorAs(t, err, &egress)
			assert.Equal(t, "policy", egress.Stage)
			assert.Contains(t, egress.Error(), tc.detail)
			assert.Nil(t, conn)
		})
	}
}

func TestBoundDNSFailureRemainsAnEgressErrorAndStopsDiagnosis(t *testing.T) {
	server, err := net.ListenPacket("udp4", "127.0.0.1:0")
	require.NoError(t, err)
	done := make(chan struct{})
	var queries atomic.Int32
	go func() {
		defer close(done)
		buf := make([]byte, 4096)
		for {
			n, peer, readErr := server.ReadFrom(buf)
			if readErr != nil {
				return
			}
			var query dnsmessage.Message
			if query.Unpack(buf[:n]) != nil {
				continue
			}
			queries.Add(1)
			reply := dnsmessage.Message{Header: dnsmessage.Header{ID: query.Header.ID, Response: true,
				RecursionAvailable: true, RCode: dnsmessage.RCodeNameError}, Questions: query.Questions}
			if payload, packErr := reply.Pack(); packErr == nil {
				_, _ = server.WriteTo(payload, peer)
			}
		}
	}()
	t.Cleanup(func() {
		_ = server.Close()
		<-done
	})
	opts := ClientOptions{OutboundNetwork: &config.OutboundNetworkConfig{DNS: config.OutboundDNSConfig{
		Mode: "bound", Servers: []string{server.LocalAddr().String()},
	}}}
	plan, err := ResolveOutboundPlan(opts)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	const host = "unresolvable-fixture.example.test."
	conn, err := plan.DialContext(ctx, "tcp", net.JoinHostPort(host, "80"))
	if conn != nil {
		_ = conn.Close()
	}
	var egress *EgressError
	require.ErrorAs(t, err, &egress)
	assert.Equal(t, "dns", egress.Stage)
	assert.Nil(t, conn)
	result := DiagnoseNetwork(ctx, "http://"+host+":80", opts)
	require.Len(t, result, 1)
	assert.Equal(t, "dns", result[0].Stage)
	assert.False(t, result[0].Success)
	assert.NotEmpty(t, result[0].Error)
	assert.Empty(t, result[0].RemoteAddress)
	assert.Positive(t, queries.Load())
}
