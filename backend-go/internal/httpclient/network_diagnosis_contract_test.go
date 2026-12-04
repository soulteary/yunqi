package httpclient

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNetworkDiagnosisDistinguishesDirectAndProxySockets(t *testing.T) {
	var requests atomic.Int32
	fixture := func() *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(server.Close)
		return server
	}
	direct, proxy := fixture(), fixture()
	for _, tc := range []struct {
		mode       string
		prefer     bool
		wantBranch []string
		wantRemote []string
	}{
		{"direct", true, []string{"direct"}, []string{direct.Listener.Addr().String()}},
		{"proxy", true, []string{"proxy"}, []string{proxy.Listener.Addr().String()}},
		{"direct_first", false, []string{"direct", "proxy"}, []string{direct.Listener.Addr().String(), proxy.Listener.Addr().String()}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			options := ClientOptions{ProxyURL: proxy.URL, ProxyPreferDirect: tc.prefer,
				OutboundNetwork: &config.OutboundNetworkConfig{ProxyMode: tc.mode}}
			results := DiagnoseNetwork(t.Context(), direct.URL, options)
			require.Len(t, results, len(tc.wantBranch))
			for index, result := range results {
				assert.Equal(t, tc.wantBranch[index], result.Branch)
				assert.Equal(t, "complete", result.Stage)
				assert.True(t, result.Success)
				assert.Empty(t, result.Error)
				assert.Equal(t, tc.wantRemote[index], result.RemoteAddress)
				assert.NotEmpty(t, result.LocalAddress)
				assert.Equal(t, results[0].Fingerprint, result.Fingerprint)
			}
		})
	}
	assert.Zero(t, requests.Load(), "socket diagnostics must not send HTTP requests")
}

func TestNetworkDiagnosisReportsTLSAndConfigurationOutcomes(t *testing.T) {
	var requests atomic.Int32
	tlsFixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(tlsFixture.Close)
	for _, tc := range []struct {
		name, endpoint string
		options        ClientOptions
		stage          string
		success        bool
	}{
		{"local self-signed fixture allowed", tlsFixture.URL, ClientOptions{Insecure: true}, "complete", true},
		{"local untrusted certificate", tlsFixture.URL, ClientOptions{}, "tls", false},
		{"invalid URL", "://invalid.example.test", ClientOptions{}, "config", false},
		{"invalid profile", tlsFixture.URL, ClientOptions{OutboundNetwork: &config.OutboundNetworkConfig{ProxyMode: "unknown"}}, "config", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := DiagnoseNetwork(t.Context(), tc.endpoint, tc.options)
			require.Len(t, result, 1)
			assert.Equal(t, tc.stage, result[0].Stage)
			assert.Equal(t, tc.success, result[0].Success)
			if tc.success {
				assert.Empty(t, result[0].Error)
			} else {
				assert.NotEmpty(t, result[0].Error)
			}
		})
	}
	assert.Zero(t, requests.Load())
}

func TestNetworkInterfaceInventoryIncludesLoopbackAndBindingStatus(t *testing.T) {
	interfaces, err := ListNetworkInterfaces()
	require.NoError(t, err)
	for _, entry := range interfaces {
		assert.NotEmpty(t, entry.Name)
		assert.Positive(t, entry.Index)
		assert.Equal(t, interfaceBindingSupported, entry.BindingSupported)
		if !entry.Loopback || !entry.Up || len(entry.Addresses) == 0 {
			continue
		}
		fixture, err := net.InterfaceByIndex(entry.Index)
		require.NoError(t, err)
		assert.Equal(t, fixture.Name, entry.Name)
		assert.NotZero(t, fixture.Flags&net.FlagLoopback)
		return
	}
	t.Skip("host exposes no active loopback interface")
}

func TestOutboundContextSnapshotsConfiguredChannelOptions(t *testing.T) {
	ctx := context.Background()
	assert.Equal(t, ctx, WithOutboundContext(ctx, nil))
	_, ok := OutboundOptionsFromContext(ctx)
	assert.False(t, ok)
	channel := &config.UpstreamConfig{ProxyURL: "http://127.0.0.1:21555", ProxyPreferDirect: true,
		OutboundNetwork: &config.OutboundNetworkConfig{ProxyMode: "direct_first", AddressFamily: "ipv4"}}
	derived := WithOutboundContext(ctx, channel)
	channel.OutboundNetwork.AddressFamily = "ipv6"
	opts, ok := OutboundOptionsFromContext(derived)
	require.True(t, ok)
	assert.Equal(t, "ipv4", opts.OutboundNetwork.AddressFamily)
	assert.Equal(t, channel.ProxyURL, opts.ProxyURL)
	assert.True(t, opts.ProxyPreferDirect)
	plan, err := ResolveOutboundPlan(opts)
	require.NoError(t, err)
	assert.Equal(t, "ipv4", plan.Config.AddressFamily)
	proxy, err := url.Parse(plan.ProxyURL)
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1", proxy.Hostname())
	assert.True(t, plan.PreferDirect)
	assert.Len(t, strings.TrimSpace(plan.Fingerprint), 64)
}
