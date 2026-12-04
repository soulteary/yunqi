package httpclient

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTransportProxyConfigurationPreservesExpectedProtocolBehavior(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "http://upstream.example.test", nil)
	for _, tc := range []struct {
		name, address string
		wantProxy     bool
		http2         bool
	}{
		{"empty proxy", "", false, true},
		{"malformed proxy", "://malformed.example.test", false, true},
		{"unsupported protocol", "fixture://127.0.0.1:21555", false, true},
		{"HTTP proxy", "http://127.0.0.1:21555", true, true},
		{"HTTPS proxy", "https://127.0.0.1:21555", true, true},
		{"SOCKS proxy", "socks5://fixture-user:fixture-password@127.0.0.1:21555", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := buildTransport(false, time.Second, false)
			applyProxy(transport, tc.address)
			assert.Equal(t, tc.http2, transport.ForceAttemptHTTP2)
			assert.NotNil(t, transport.DialContext)
			if tc.wantProxy {
				require.NotNil(t, transport.Proxy)
				address, err := transport.Proxy(request)
				require.NoError(t, err)
				assert.Equal(t, tc.address, address.String())
			} else {
				assert.Nil(t, transport.Proxy)
			}
		})
	}
}

func TestOutboundClientBuildsScopedStreamingAndSOCKSTransports(t *testing.T) {
	manager := &ClientManager{clients: make(map[string]*http.Client)}
	opts := ClientOptions{Stream: true, Timeout: 3 * time.Second, ResponseHeaderTimeout: 7 * time.Second,
		ProxyURL: "socks5h://fixture-user:fixture-password@127.0.0.1:21555", OutboundNetwork: &config.OutboundNetworkConfig{ProxyMode: "proxy"}}
	client := manager.NewClient(opts)
	require.NotNil(t, client)
	assert.Zero(t, client.Timeout)
	policy, ok := client.Transport.(*policyTransport)
	require.True(t, ok)
	guard, ok := policy.base.(*metadataGuardTransport)
	require.True(t, ok)
	transport, ok := guard.base.(*http.Transport)
	require.True(t, ok)
	assert.True(t, transport.DisableCompression)
	assert.False(t, transport.ForceAttemptHTTP2)
	assert.Equal(t, 7*time.Second, transport.ResponseHeaderTimeout)
	assert.NotNil(t, transport.DialContext)
	assert.Empty(t, manager.clients)
	client.CloseIdleConnections()
}

func TestPolicyTransportRejectsChangedSnapshotsAndClosesRequestBodies(t *testing.T) {
	for _, tc := range []struct {
		name, fingerprint, stage string
		opts                     ClientOptions
	}{
		{"changed snapshot", "fixture-obsolete-plan", "interface", ClientOptions{}},
		{"invalid configuration", "fixture-config", "config", ClientOptions{OutboundNetwork: &config.OutboundNetworkConfig{ProxyMode: "invalid"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &transportPolicyBody{Reader: strings.NewReader("fixture request"), t: t}
			req := httptest.NewRequest(http.MethodPost, "http://fixture.example.test", body)
			base := &transportPolicyStub{t: t}
			transport := &policyTransport{base: base, opts: tc.opts, fingerprint: tc.fingerprint}
			response, err := transport.RoundTrip(req)
			var egress *EgressError
			require.ErrorAs(t, err, &egress)
			assert.Equal(t, tc.stage, egress.Stage)
			assert.Nil(t, response)
			assert.Equal(t, 1, body.closed)
		})
	}
}

func TestOutboundDialRespectsRequestedAddressFamilyOnLoopback(t *testing.T) {
	for _, tc := range []struct{ family, network, address string }{
		{"ipv4", "tcp4", "127.0.0.1:0"},
		{"ipv6", "tcp6", "[::1]:0"},
	} {
		t.Run(tc.family, func(t *testing.T) {
			listener, err := net.Listen(tc.network, tc.address)
			if err != nil && tc.family == "ipv6" {
				t.Skip("host has no IPv6 loopback listener")
			}
			require.NoError(t, err)
			t.Cleanup(func() { _ = listener.Close() })
			plan, err := ResolveOutboundPlan(ClientOptions{OutboundNetwork: &config.OutboundNetworkConfig{AddressFamily: tc.family}})
			require.NoError(t, err)
			conn, err := plan.DialContext(t.Context(), "tcp", listener.Addr().String())
			require.NoError(t, err)
			assert.Equal(t, listener.Addr().String(), conn.RemoteAddr().String())
			assert.NoError(t, conn.Close())
		})
	}
}

type transportPolicyBody struct {
	io.Reader
	t      *testing.T
	closed int
}

func (b *transportPolicyBody) Close() error {
	b.closed++
	if b.closed > 1 {
		b.t.Error("request body closed more than once")
	}
	return nil
}

type transportPolicyStub struct{ t *testing.T }

func (stub *transportPolicyStub) RoundTrip(*http.Request) (*http.Response, error) {
	stub.t.Fatal("rejected plan reached configured transport")
	return nil, nil
}
