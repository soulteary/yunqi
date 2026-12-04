package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/session"
	"github.com/soulteary/yunqi/internal/warmup"
	"github.com/stretchr/testify/require"
)

func TestChannelSchedulerStatsUseRequestedProtocol(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	fixture := `{
		"upstream":[{"name":"first","serviceType":"claude","baseUrl":"https://first.invalid","apiKeys":["first-key"],"status":"active"},
		            {"name":"second","serviceType":"claude","baseUrl":"https://second.invalid","apiKeys":["second-key"],"status":"active"}],
		"geminiUpstream":[{"name":"gemini","serviceType":"gemini","baseUrl":"https://gemini.invalid","apiKeys":["gemini-key"]}],
		"chatUpstream":[{"name":"disabled-chat","serviceType":"openai","baseUrl":"https://chat.invalid","apiKeys":["chat-key"],"status":"disabled"}]
	}`
	require.NoError(t, os.WriteFile(path, []byte(fixture), 0600))
	cfg, err := config.NewConfigManager(path, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cfg.Close()) })
	trackers := make([]*metrics.MetricsManager, 5)
	for index := range trackers {
		trackers[index] = metrics.NewMetricsManagerWithConfig(7+index, 0.3)
		t.Cleanup(trackers[index].Stop)
	}
	affinity := session.NewTraceAffinityManagerWithTTL(3 * time.Minute)
	t.Cleanup(affinity.Stop)
	urlManager := warmup.NewURLManager(time.Minute, 3)
	sch := scheduler.NewChannelScheduler(cfg, trackers[0], trackers[1], trackers[2], trackers[3], trackers[4], affinity, urlManager)
	t.Cleanup(sch.GetVectorsMetricsManager().Stop)
	app := httpbridge.NewApp()
	app.Get("/api/messages/channels/scheduler/stats", GetSchedulerStats(sch))
	handler := httpbridge.Handler(app)

	for _, tc := range []struct {
		protocol   string
		count      int
		windowSize int
	}{
		{"messages", 2, 7},
		{"unknown", 2, 7},
		{"responses", 0, 8},
		{"Gemini", 1, 9},
		{"chat", 0, 10},
		{"images", 0, 11},
		{"vectors", 0, sch.GetVectorsMetricsManager().GetWindowSize()},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/messages/channels/scheduler/stats?type="+tc.protocol, nil)
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			require.Equal(t, http.StatusOK, res.Code, res.Body.String())
			var stats struct {
				ActiveChannelCount, WindowSize int
				MultiChannelMode               bool
				TraceAffinityTTL               string
			}
			require.NoError(t, json.Unmarshal(res.Body.Bytes(), &stats))
			require.Equal(t, tc.count, stats.ActiveChannelCount)
			require.Equal(t, tc.count > 1, stats.MultiChannelMode)
			require.Equal(t, tc.windowSize, stats.WindowSize)
			require.Equal(t, "3m0s", stats.TraceAffinityTTL)
		})
	}
}

func TestKeyMetricsSnapshotsExposeCountsAndMaskedKey(t *testing.T) {
	manager := metrics.NewMetricsManager()
	t.Cleanup(manager.Stop)
	const baseURL, key, serviceType = "https://metrics.invalid", "pk-fixture-long-key-1234", "openai"
	manager.RecordSuccess(baseURL, key, serviceType, "fixture-model")
	for i := 0; i < 5; i++ {
		manager.RecordFailure(baseURL, key, serviceType, "")
	}
	app := httpbridge.NewApp()
	app.Get("/keys/metrics", GetAllKeyMetrics(manager))
	app.Get("/responses/channels/metrics", GetResponsesChannelMetrics(manager))
	handler := httpbridge.Handler(app)

	for _, path := range []string{"/keys/metrics", "/responses/channels/metrics"} {
		t.Run(path, func(t *testing.T) {
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
			require.Equal(t, http.StatusOK, res.Code, res.Body.String())
			require.NotContains(t, res.Body.String(), key)
			var entries []struct {
				BaseURL, KeyMask, CircuitState           string
				RequestCount, SuccessCount, FailureCount int
				SuccessRate                              float64
				LastSuccessAt, LastFailureAt             time.Time
				CircuitBrokenAt, NextRetryAt             time.Time
			}
			require.NoError(t, json.Unmarshal(res.Body.Bytes(), &entries))
			require.Len(t, entries, 1)
			entry := entries[0]
			require.Equal(t, baseURL+"/v1", entry.BaseURL)
			require.NotEmpty(t, entry.KeyMask)
			require.Equal(t, 6, entry.RequestCount)
			require.Equal(t, 1, entry.SuccessCount)
			require.Equal(t, 5, entry.FailureCount)
			require.InDelta(t, 100.0/6, entry.SuccessRate, 0.001)
			require.Equal(t, "open", entry.CircuitState)
			require.False(t, entry.LastSuccessAt.IsZero())
			require.False(t, entry.LastFailureAt.IsZero())
			require.False(t, entry.CircuitBrokenAt.IsZero())
			require.True(t, entry.NextRetryAt.After(entry.CircuitBrokenAt))
		})
	}
}
