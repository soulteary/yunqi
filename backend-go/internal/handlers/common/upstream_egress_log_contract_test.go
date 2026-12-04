package common

import (
	"bytes"
	"encoding/base64"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpstreamEgressDiagnosticsRedactProxyCredentials(t *testing.T) {
	const username, password = "fixture-proxy-user", "fixture-proxy-password"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("Proxy-Authorization"))
		_, _ = io.WriteString(w, "fixture direct response")
	}))
	t.Cleanup(upstream.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Basic "+base64.StdEncoding.EncodeToString([]byte(username+":"+password)), r.Header.Get("Proxy-Authorization"))
		assert.Equal(t, upstream.URL+"/fixture", r.URL.String())
		_, _ = io.WriteString(w, "fixture proxy response")
	}))
	t.Cleanup(proxy.Close)
	proxyURL, err := url.Parse(proxy.URL)
	require.NoError(t, err)
	proxyURL.User = url.UserPassword(username, password)

	for _, tc := range []struct {
		mode, response string
	}{
		{mode: "direct", response: "fixture direct response"},
		{mode: "proxy", response: "fixture proxy response"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			var logged egressFixtureLog
			previous := log.Writer()
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(previous) })
			request, err := http.NewRequest(http.MethodPost, upstream.URL+"/fixture", strings.NewReader(`{"fixture":true}`))
			require.NoError(t, err)
			channel := &config.UpstreamConfig{
				BaseURL: upstream.URL, ServiceType: "openai", ProxyURL: proxyURL.String(), OutboundNetwork: &config.OutboundNetworkConfig{ProxyMode: tc.mode},
			}
			resp, err := SendRequest(request, channel, &config.EnvConfig{EnableRequestLogs: true}, false, "Chat")
			require.NoError(t, err)
			t.Cleanup(func() { _ = resp.Body.Close() })
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.Equal(t, tc.response, string(body))
			output := logged.String()
			assert.Contains(t, output, "[Chat-Egress] source=logical_channel")
			assert.Contains(t, output, "[Chat-Egress] local=")
			assert.NotContains(t, output, password)
			if tc.mode == "proxy" {
				assert.Contains(t, output, "[Chat-Request-Proxy]")
				assert.Contains(t, output, proxyURL.Host)
			} else {
				assert.NotContains(t, output, "[Chat-Request-Proxy]")
			}
		})
	}
}

type egressFixtureLog struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (l *egressFixtureLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buffer.Write(p)
}

func (l *egressFixtureLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buffer.String()
}
