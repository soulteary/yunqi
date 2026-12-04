package httpclient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGuardedTransportRejectsResolutionFailuresBeforeCallingBase(t *testing.T) {
	for _, key := range []string{"YUNQI_OUTBOUND_ALLOWED_HOSTS", "YUNQI_OUTBOUND_ALLOWED_PORTS", "YUNQI_OUTBOUND_PRIVATE_CIDRS"} {
		t.Setenv(key, "")
	}
	t.Setenv("YUNQI_OUTBOUND_BLOCK_PRIVATE", "true")
	for _, tc := range []struct {
		name, stage, detail string
		lookup              func(context.Context, string) ([]net.IPAddr, error)
	}{
		{"underlying egress failure", "dns", "fixture DNS unavailable", func(_ context.Context, _ string) ([]net.IPAddr, error) {
			return nil, &EgressError{Stage: "dns", Err: errors.New("fixture DNS unavailable")}
		}},
		{"resolver missing answer", "policy", "cannot resolve restricted outbound destination", func(_ context.Context, _ string) ([]net.IPAddr, error) {
			return nil, errors.New("fixture resolver failure")
		}},
		{"resolved address violates policy", "policy", "private outbound address is not allowed", func(_ context.Context, _ string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guard := &metadataGuardTransport{base: roundTripFunc(func(*http.Request) (*http.Response, error) {
				t.Error("unsuitable destination reached the test transport")
				return nil, nil
			}), privateLookup: tc.lookup}
			request := httptest.NewRequest(http.MethodGet, "http://fixture.example.test/", nil)
			response, err := guard.RoundTrip(request)
			var egress *EgressError
			require.ErrorAs(t, err, &egress)
			assert.Equal(t, tc.stage, egress.Stage)
			assert.Contains(t, egress.Error(), tc.detail)
			assert.Nil(t, response)
		})
	}
}

func TestTemporaryStandardAndStreamingClientsRetainTheirTransportOptions(t *testing.T) {
	manager := newTestManager()
	standard := manager.NewClient(ClientOptions{Timeout: 2 * time.Second, Insecure: true})
	stream := manager.NewClient(ClientOptions{Stream: true, Timeout: 9 * time.Second, ResponseHeaderTimeout: time.Second})
	t.Cleanup(standard.CloseIdleConnections)
	t.Cleanup(stream.CloseIdleConnections)
	assert.Equal(t, 2*time.Second, standard.Timeout)
	assert.Zero(t, stream.Timeout)
	standardGuard, ok := standard.Transport.(*metadataGuardTransport)
	require.True(t, ok)
	standardTransport, ok := standardGuard.base.(*http.Transport)
	require.True(t, ok)
	require.NotNil(t, standardTransport.TLSClientConfig)
	assert.True(t, standardTransport.TLSClientConfig.InsecureSkipVerify)
	streamGuard, ok := stream.Transport.(*metadataGuardTransport)
	require.True(t, ok)
	streamTransport, ok := streamGuard.base.(*http.Transport)
	require.True(t, ok)
	assert.Equal(t, time.Second, streamTransport.ResponseHeaderTimeout)
	assert.True(t, streamTransport.DisableCompression)
}

func TestDefaultOutboundTransportClonesTransportSettings(t *testing.T) {
	base, ok := http.DefaultTransport.(*http.Transport)
	require.True(t, ok)
	guard, ok := DefaultOutboundTransport(nil).(*metadataGuardTransport)
	require.True(t, ok)
	clone, ok := guard.base.(*http.Transport)
	require.True(t, ok)
	assert.NotSame(t, base, clone)
	assert.Equal(t, base.MaxIdleConns, clone.MaxIdleConns)
	assert.Equal(t, base.IdleConnTimeout, clone.IdleConnTimeout)
	assert.NotNil(t, clone.DialContext)
	guard.CloseIdleConnections()
}

func TestOutboundDialRejectsLiteralOutsideRequestedAddressFamily(t *testing.T) {
	plan, err := ResolveOutboundPlan(ClientOptions{OutboundNetwork: &config.OutboundNetworkConfig{AddressFamily: "ipv6"}})
	require.NoError(t, err)
	conn, err := plan.DialContext(t.Context(), "tcp", "127.0.0.1:1")
	if conn != nil {
		_ = conn.Close()
	}
	var egress *EgressError
	require.ErrorAs(t, err, &egress)
	assert.Equal(t, "address_family", egress.Stage)
	assert.Nil(t, conn)
}

func TestGuardedTransportRespectsCancellationAndMissingRequest(t *testing.T) {
	guard := &metadataGuardTransport{base: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("invalid or cancelled fixture request reached transport")
		return nil, nil
	}), lookup: func(_ context.Context, _ string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
	}}
	response, err := guard.RoundTrip(nil)
	require.ErrorContains(t, err, "missing request URL")
	assert.Nil(t, response)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://fixture.example.test/", nil)
	response, err = guard.RoundTrip(req)
	require.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, response)
}

func TestClientManagerPreservesDirectFirstStreamingOptions(t *testing.T) {
	manager := newTestManager()
	opts := ClientOptions{Stream: true, ProxyURL: "http://127.0.0.1:21555", ProxyPreferDirect: true,
		Timeout: 9 * time.Second, ResponseHeaderTimeout: 250 * time.Millisecond}
	uncached := manager.NewClient(opts)
	otherUncached := manager.NewClient(opts)
	assert.NotSame(t, uncached, otherUncached)
	assert.Empty(t, manager.clients)
	cached := manager.GetClient(opts)
	assert.Same(t, cached, manager.GetClient(opts))
	assert.Len(t, manager.clients, 1)
	for _, client := range []*http.Client{uncached, otherUncached, cached} {
		t.Cleanup(client.CloseIdleConnections)
		assert.Zero(t, client.Timeout)
		directFirst, ok := client.Transport.(*directFirstRoundTripper)
		require.True(t, ok)
		for _, branch := range []http.RoundTripper{directFirst.direct, directFirst.proxied} {
			guard, ok := branch.(*metadataGuardTransport)
			require.True(t, ok)
			transport, ok := guard.base.(*http.Transport)
			require.True(t, ok)
			assert.True(t, transport.DisableCompression)
			assert.Equal(t, 250*time.Millisecond, transport.ResponseHeaderTimeout)
		}
	}
}
