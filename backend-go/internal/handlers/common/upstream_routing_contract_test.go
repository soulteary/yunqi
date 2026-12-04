package common

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/httpclient"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/soulteary/yunqi/internal/warmup"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpstreamFailoverKeepsCredentialsOnBoundEndpoints(t *testing.T) {
	var mu sync.Mutex
	var attempts []string
	newEndpoint := func(label string, status int, payload string) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			attempts = append(attempts, label+":"+r.Header.Get("X-Fixture-Key"))
			mu.Unlock()
			w.WriteHeader(status)
			_, _ = io.WriteString(w, payload)
		}))
		t.Cleanup(server.Close)
		return server
	}
	primary := newEndpoint("primary", http.StatusBadGateway, `{"error":{"message":"Temporary provider failure"}}`)
	backup := newEndpoint("backup", http.StatusOK, `{"fixture":"ready"}`)
	cfg, sch, mm, cleanup := newTestFailoverDependencies(t, config.UpstreamConfig{
		Name: "fixture", ChannelUID: "endpoint-fixture", Status: "active", ServiceType: "claude",
		BaseURLs: []string{primary.URL, backup.URL},
		APIKeys:  []string{"fixture-backup", "fixture-primary"},
		APIKeyConfigs: []config.APIKeyConfig{
			{Key: "fixture-backup", BaseURL: backup.URL},
			{Key: "fixture-primary", BaseURL: primary.URL},
		},
	})
	t.Cleanup(cleanup)
	channel := cfg.GetConfig().Upstream[0]
	rec := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(rec)
	body := `{"model":"fixture","messages":[{"role":"user","content":"List books"}]}`
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)))
	env := &config.EnvConfig{LogLevel: "info"}

	var failedURLs, successfulURLs []string
	handled, key, index, failover, _, err := TryUpstreamWithAllKeys(
		c, env, cfg, sch, scheduler.ChannelKindMessages, "Messages", mm, &channel,
		BuildDefaultURLResults([]string{primary.URL, backup.URL}), []byte(body), nil, false,
		func(upstream *config.UpstreamConfig, failed map[string]bool) (string, error) {
			return cfg.GetNextAPIKey(upstream, failed, "Messages")
		},
		func(c fiber.Ctx, upstream *config.UpstreamConfig, key string) (*http.Request, error) {
			req, err := http.NewRequestWithContext(httpbridge.Request(c).Context(), http.MethodPost, upstream.BaseURL, strings.NewReader(body))
			if err == nil {
				req.Header.Set("X-Fixture-Key", key)
			}
			return req, err
		},
		func(string) {}, func(url string) { failedURLs = append(failedURLs, url) }, func(url string) { successfulURLs = append(successfulURLs, url) },
		func(c fiber.Ctx, resp *http.Response, _ *config.UpstreamConfig, _ string, _ []byte) (*types.Usage, error) {
			defer func() { _ = resp.Body.Close() }()
			return nil, PassthroughResponse(c, resp)
		},
		"fixture", "", 0, sch.GetChannelLogStore(scheduler.ChannelKindMessages),
	)
	require.NoError(t, err)
	assert.True(t, handled)
	assert.Nil(t, failover)
	assert.Equal(t, "fixture-backup", key)
	assert.Equal(t, 1, index)
	assert.Equal(t, []string{primary.URL}, failedURLs)
	assert.Equal(t, []string{backup.URL}, successfulURLs)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"fixture":"ready"}`, rec.Body.String())
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"primary:fixture-primary", "backup:fixture-backup"}, attempts)
}

func TestUpstreamFailoverRejectsMissingDependenciesAndInvalidEgress(t *testing.T) {
	up := &config.UpstreamConfig{APIKeys: []string{"fixture-key"}}
	invalid := &config.UpstreamConfig{
		APIKeys: []string{"fixture-key"}, OutboundNetwork: &config.OutboundNetworkConfig{ProxyMode: "proxy"},
	}
	mm := metrics.NewMetricsManager()
	defer mm.Stop()
	urls := BuildDefaultURLResults([]string{"https://example.test"})
	next := func(*config.UpstreamConfig, map[string]bool) (string, error) {
		t.Error("route selection should stop before asking for a credential")
		return "", nil
	}
	build := func(fiber.Ctx, *config.UpstreamConfig, string) (*http.Request, error) {
		t.Error("invalid route unexpectedly built a request")
		return nil, nil
	}
	success := func(fiber.Ctx, *http.Response, *config.UpstreamConfig, string, []byte) (*types.Usage, error) {
		t.Error("invalid route unexpectedly received an upstream response")
		return nil, nil
	}
	for _, tc := range []struct {
		name    string
		channel *config.UpstreamConfig
		mm      *metrics.MetricsManager
		urls    []warmup.URLLatencyResult
		next    NextAPIKeyFunc
		egress  bool
	}{
		{name: "missing channel", mm: mm, urls: urls, next: next},
		{name: "channel without credentials", channel: &config.UpstreamConfig{}, mm: mm, urls: urls, next: next},
		{name: "missing metrics", channel: up, urls: urls, next: next},
		{name: "missing credential selector", channel: up, mm: mm, urls: urls},
		{name: "missing endpoints", channel: up, mm: mm, next: next},
		{name: "proxy mode without proxy configuration", channel: invalid, mm: mm, urls: urls, next: next, egress: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := httpbridge.TestContext(httptest.NewRecorder())
			handled, key, _, failover, usage, err := TryUpstreamWithAllKeys(
				c, &config.EnvConfig{}, nil, nil, scheduler.ChannelKindMessages, "Messages", tc.mm, tc.channel, tc.urls,
				nil, nil, false, tc.next, build, nil, nil, nil, success, "fixture", "", 0, nil,
			)
			assert.False(t, handled)
			assert.Empty(t, key)
			assert.Nil(t, failover)
			assert.Nil(t, usage)
			if tc.egress {
				assert.True(t, httpclient.IsEgressError(err), "unexpected error: %v", err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}
