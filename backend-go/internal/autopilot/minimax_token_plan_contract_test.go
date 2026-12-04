package autopilot

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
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
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer sk-cp-fixture" || r.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("unexpected quota request: method=%s, headers=%v", r.Method, r.Header)
		}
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
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if !slices.Equal(called, []string{primary, fallback}) {
		t.Fatalf("requested endpoints = %v", called)
	}
	if usage.SourceURL != fallback || usage.FetchedAt.Before(before) || len(usage.Models) != 2 {
		t.Fatalf("unexpected quota snapshot: %+v", usage)
	}
	first, second := usage.Models[0], usage.Models[1]
	if first.ModelName != "model-a" || first.CurrentIntervalRemainingPercent != 75 || first.CurrentWeeklyRemainingPercent != 0 || first.RemainsTimeMs != 7000 {
		t.Fatalf("unexpected first model usage: %+v", first)
	}
	if second.ModelName != "model-b" || second.CurrentIntervalRemainingPercent != 0 || second.CurrentWeeklyRemainingPercent != 0 {
		t.Fatalf("unexpected second model usage: %+v", second)
	}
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
	if store == nil {
		t.Fatal("open profile store")
	}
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
	if err := store.Upsert(profile); err != nil {
		t.Fatal(err)
	}
	usage, cached, err := manager.RefreshMiniMaxTokenPlanUsage(context.Background(), profile.EndpointUID, false)
	if err != nil || !cached || usage == nil || len(usage.Models) != 1 || usage.Models[0].ModelName != "cached-model" {
		t.Fatalf("cached refresh = (%+v, %t, %v)", usage, cached, err)
	}
	usage.Models[0].ModelName = "changed"
	cachedProfile := store.Get(profile.EndpointUID)
	if cachedProfile.MiniMaxTokenPlanUsage.Models[0].ModelName != "cached-model" {
		t.Fatalf("changing the response mutated the stored snapshot: %+v", cachedProfile.MiniMaxTokenPlanUsage)
	}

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
			if usage != nil || cached || err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("forced refresh = (%+v, %t, %v), want %q error", usage, cached, err, tc.wantError)
			}
		})
	}

	profile.KeyHash = KeyHashFromAPIKey("rotated-key")
	profile.MiniMaxTokenPlanUsage.FetchedAt = time.Now().Add(-2 * miniMaxTokenPlanUsageTTL)
	if err := store.Upsert(profile); err != nil {
		t.Fatal(err)
	}
	usage, cached, err = manager.RefreshMiniMaxTokenPlanUsage(context.Background(), profile.EndpointUID, false)
	if usage != nil || cached || err == nil || !strings.Contains(err.Error(), "无法解析 endpoint 凭证") {
		t.Fatalf("expired refresh = (%+v, %t, %v), want a current credential error", usage, cached, err)
	}
}
