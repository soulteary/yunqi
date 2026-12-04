package autopilot

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

type miniMaxPlanTransport func(*http.Request) (*http.Response, error)

func (f miniMaxPlanTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestMiniMaxPlanFallsBackToOfficialUsageEndpoint(t *testing.T) {
	const (
		primary  = "https://api.minimax.io/v1/api/openplatform/coding_plan/remains"
		fallback = "https://www.minimax.io/v1/token_plan/remains"
	)
	var called []string
	fetcher := &MiniMaxTokenPlanFetcher{HTTPClient: &http.Client{Transport: miniMaxPlanTransport(func(r *http.Request) (*http.Response, error) {
		called = append(called, r.URL.String())
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "Bearer sk-cp-fixture", r.Header.Get("Authorization"))
		require.Equal(t, "application/json", r.Header.Get("Content-Type"))
		if r.URL.String() == primary {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("unavailable"))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{
			"model_remains": [
				{"model_name":" "},
				{"model_name":"model-a", "current_interval_total_count":100, "current_interval_usage_count":25,
				 "current_weekly_remaining_percent":-3, "remains_time":7000},
				{"model_name":"model-b", "current_weekly_total_count":100, "current_weekly_usage_count":125}
			]
		}`))}, nil
	})}}
	before := time.Now()
	usage, err := fetcher.Fetch(context.Background(), "https://api.minimax.io/anthropic", "sk-cp-fixture")
	require.NoError(t, err)
	require.Equal(t, []string{primary, fallback}, called)
	require.NotNil(t, usage)
	require.Equal(t, fallback, usage.SourceURL)
	require.False(t, usage.FetchedAt.Before(before), "fetch time predates the request")
	require.Len(t, usage.Models, 2)

	first, second := usage.Models[0], usage.Models[1]
	require.Equal(t, "model-a", first.ModelName)
	require.EqualValues(t, 75, first.CurrentIntervalRemainingPercent)
	require.Zero(t, first.CurrentWeeklyRemainingPercent)
	require.EqualValues(t, 7000, first.RemainsTimeMs)
	require.Equal(t, "model-b", second.ModelName)
	require.Zero(t, second.CurrentIntervalRemainingPercent)
	require.Zero(t, second.CurrentWeeklyRemainingPercent)
}

func TestMiniMaxPlanRejectsInvalidUsageResponses(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		wantError string
	}{
		{"http error", http.StatusTooManyRequests, `{"model_remains":[{"model_name":"fixture"}]}`, "HTTP 429"},
		{"invalid JSON", http.StatusOK, `{"model_remains":`, "解析"},
		{"provider error", http.StatusOK, `{"base_resp":{"status_code":1001,"status_msg":"invalid scope"}}`, "1001: invalid scope"},
		{"empty models", http.StatusOK, `{"model_remains":[]}`, "未返回 model_remains"},
		{"unnamed models", http.StatusOK, `{"model_remains":[{"model_name":"  "}]}`, "未返回有效模型"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fetcher := &MiniMaxTokenPlanFetcher{
				EndpointOverride: " https://quota.example.test/plan ",
				HTTPClient: &http.Client{Transport: miniMaxPlanTransport(func(r *http.Request) (*http.Response, error) {
					if got := r.URL.String(); got != "https://quota.example.test/plan" {
						t.Fatalf("override = %q", got)
					}
					return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
				})},
			}
			usage, err := fetcher.Fetch(context.Background(), "https://relay.example.test", "sk-cp-fixture")
			if usage != nil || err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("Fetch = (%+v, %v), want %q error without a snapshot", usage, err, tc.wantError)
			}
		})
	}

	for _, base := range []string{"https://%", "https://api.minimax.io.example.test"} {
		usage, err := (*MiniMaxTokenPlanFetcher)(nil).Fetch(context.Background(), base, "sk-cp-fixture")
		if usage != nil || err == nil || !strings.Contains(err.Error(), "官方端点") {
			t.Fatalf("Fetch from %q = (%+v, %v), want official endpoint error", base, usage, err)
		}
	}
}

func TestMiniMaxPlanRefreshReturnsIndependentCacheAndChecksCurrentCredentials(t *testing.T) {
	store := newTestProfileStore(t)
	require.NotNil(t, store)
	manager := &Manager{
		store: store,
		cfgManager: newProxyTestConfigManager(t, config.UpstreamConfig{
			ChannelUID: "channel-plan", ServiceType: "claude", BaseURL: "https://api.minimax.io", APIKeys: []string{"sk-payg-fixture"},
		}),
	}
	profile := &KeyEndpointProfile{
		EndpointUID: "endpoint-plan", ChannelUID: "channel-plan", BaseURL: "https://api.minimax.io",
		MetricsKey: KeyHashFromAPIKey("sk-payg-fixture"),
		MiniMaxTokenPlanUsage: &MiniMaxTokenPlanUsage{
			FetchedAt: time.Now(), SourceURL: "https://api.minimax.io/quota",
			Models: []MiniMaxTokenPlanModelUsage{{ModelName: "cached-model"}},
		},
	}
	require.NoError(t, store.Upsert(profile))
	usage, cached, err := manager.RefreshMiniMaxTokenPlanUsage(context.Background(), profile.EndpointUID, false)
	require.NoError(t, err)
	require.True(t, cached)
	require.NotNil(t, usage)
	require.Len(t, usage.Models, 1)
	require.Equal(t, "cached-model", usage.Models[0].ModelName)
	usage.Models[0].ModelName = "changed"
	cachedProfile := store.Get(profile.EndpointUID)
	require.Equal(t, "cached-model", cachedProfile.MiniMaxTokenPlanUsage.Models[0].ModelName)

	for _, tc := range []struct {
		name      string
		manager   *Manager
		uid       string
		wantError string
	}{
		{"store unavailable", nil, profile.EndpointUID, "画像存储不可用"},
		{"unknown endpoint", manager, "missing-endpoint", "endpoint 不存在"},
		{"non-plan credential", manager, profile.EndpointUID, "不是 MiniMax Token Plan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usage, cached, err := tc.manager.RefreshMiniMaxTokenPlanUsage(context.Background(), tc.uid, true)
			require.Nil(t, usage)
			require.False(t, cached)
			require.ErrorContains(t, err, tc.wantError)
		})
	}

	profile.KeyHash = KeyHashFromAPIKey("rotated-key")
	profile.MiniMaxTokenPlanUsage.FetchedAt = time.Now().Add(-2 * miniMaxTokenPlanUsageTTL)
	require.NoError(t, store.Upsert(profile))
	usage, cached, err = manager.RefreshMiniMaxTokenPlanUsage(context.Background(), profile.EndpointUID, false)
	require.Nil(t, usage)
	require.False(t, cached)
	require.ErrorContains(t, err, "无法解析 endpoint 凭证")
}
