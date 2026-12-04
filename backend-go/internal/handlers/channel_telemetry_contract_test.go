package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

const (
	telemetryImagesBase  = "https://images.example.test"
	telemetryVectorsBase = "https://vectors.example.test"
	telemetryActiveKey   = "active-fixture-credential"
	telemetryDisabledKey = "disabled-fixture-credential"
	telemetryPastKey     = "historical-fixture-credential"
)

func TestImageAndVectorDashboardsReadTheirOwnKeyHistory(t *testing.T) {
	manager, sch := newChannelTelemetryFixture(t, &unavailableChannelTelemetryStore{})
	imageMetrics := sch.GetImagesMetricsManager()
	imageMetrics.RecordSuccess(telemetryImagesBase, telemetryActiveKey, "openai", "image-fixture")
	imageMetrics.RecordFailure(telemetryImagesBase, telemetryPastKey, "openai", "image-fixture")
	imageMetrics.RecordSuccess(telemetryImagesBase, telemetryDisabledKey, "openai", "image-fixture")
	schedulerMetrics := sch.GetVectorsMetricsManager()
	schedulerMetrics.RecordSuccess(telemetryVectorsBase, telemetryActiveKey, "openai", "text-fixture")

	app := httpbridge.NewApp()
	app.Get("/dashboard", GetChannelDashboard(manager, sch))
	app.Get("/images/metrics", GetImagesChannelMetrics(imageMetrics, manager))
	app.Get("/responses/legacy", GetChannelMetricsWithConfig(sch.GetResponsesMetricsManager(), manager, true))
	app.Get("/messages/legacy", GetChannelMetricsWithConfig(sch.GetMessagesMetricsManager(), manager, false))
	handler := httpbridge.Handler(app)
	for _, tc := range []struct {
		name, base         string
		requests, failures int
	}{
		{"images", telemetryImagesBase, 3, 1},
		{"vectors", telemetryVectorsBase, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := telemetryResponse(t, handler, http.MethodGet, "/dashboard?type="+tc.name, http.StatusOK)
			var view struct {
				Channels []struct{ BaseURL string }
				Metrics  []struct {
					RequestCount, FailureCount int
					RuntimeState               string
				}
				RecentActivity []metrics.ChannelRecentActivity
			}
			require.NoError(t, json.Unmarshal(data, &view))
			require.Len(t, view.Channels, 1)
			require.Equal(t, tc.base, view.Channels[0].BaseURL)
			require.Len(t, view.Metrics, 1)
			require.Equal(t, tc.requests, view.Metrics[0].RequestCount)
			require.Equal(t, tc.failures, view.Metrics[0].FailureCount)
			require.Equal(t, "closed", view.Metrics[0].RuntimeState)
			require.Len(t, view.RecentActivity, 1)
			require.NotEmpty(t, view.RecentActivity[0].Segments)
		})
	}

	var results []struct {
		RequestCount int
		RuntimeState string
	}
	require.NoError(t, json.Unmarshal(telemetryResponse(t, handler, http.MethodGet, "/images/metrics", http.StatusOK), &results))
	require.Len(t, results, 1)
	require.Equal(t, 3, results[0].RequestCount)
	require.Equal(t, "closed", results[0].RuntimeState)
	require.JSONEq(t, `[]`, string(telemetryResponse(t, handler, http.MethodGet, "/messages/legacy", http.StatusOK)))
	var configured []struct{ ChannelName string }
	require.NoError(t, json.Unmarshal(telemetryResponse(t, handler, http.MethodGet, "/responses/legacy", http.StatusOK), &configured))
	require.Len(t, configured, 1)
	require.Equal(t, manager.GetConfig().ResponsesUpstream[0].Name, configured[0].ChannelName)
	require.Contains(t, string(telemetryResponse(t, handler, http.MethodGet, "/dashboard", http.StatusOK)), `"channels":[]`)
}

func TestChannelLogsUseRequestedProtocolAndRouteOwnership(t *testing.T) {
	manager, sch := newChannelTelemetryFixture(t, nil)
	app := httpbridge.NewApp()
	cfg := manager.GetConfig()
	for _, tc := range []struct {
		kind     scheduler.ChannelKind
		upstream config.UpstreamConfig
	}{
		{scheduler.ChannelKindGemini, cfg.GeminiUpstream[0]},
		{scheduler.ChannelKindChat, cfg.ChatUpstream[0]},
		{scheduler.ChannelKindImages, cfg.ImagesUpstream[0]},
		{scheduler.ChannelKindVectors, cfg.VectorsUpstream[0]},
	} {
		store := sch.GetChannelLogStore(tc.kind)
		identity := metrics.GenerateMetricsIdentityKey(tc.upstream.BaseURL, telemetryActiveKey, tc.upstream.ServiceType)
		store.Record(identity, &metrics.ChannelLog{RequestID: string(tc.kind) + "-owned", ChannelName: tc.upstream.Name, Status: metrics.StatusCompleted})
		store.Record(identity, &metrics.ChannelLog{RequestID: string(tc.kind) + "-other", ChannelName: "unrelated-channel", Status: metrics.StatusCompleted})
		app.Get("/"+string(tc.kind)+"/:id/logs", GetChannelLogs(store, manager, tc.kind, nil))
	}
	handler := httpbridge.Handler(app)
	for _, kind := range []string{"gemini", "chat", "images", "vectors"} {
		body := telemetryResponse(t, handler, http.MethodGet, "/"+kind+"/0/logs", http.StatusOK)
		var details struct{ Logs []*metrics.ChannelLog }
		require.NoError(t, json.Unmarshal(body, &details))
		require.Len(t, details.Logs, 1)
		require.Equal(t, kind+"-owned", details.Logs[0].RequestID)
	}
}

func TestImageAndVectorResumeRestoreOnlyTheSelectedProtocol(t *testing.T) {
	manager, sch := newChannelTelemetryFixture(t, nil)
	app := httpbridge.NewApp()
	app.Post("/images/:id/resume", ResumeChannelWithKind(sch, manager, scheduler.ChannelKindImages))
	app.Post("/vectors/:id/resume", ResumeChannelWithKind(sch, manager, scheduler.ChannelKindVectors))
	handler := httpbridge.Handler(app)
	telemetryResponse(t, handler, http.MethodPost, "/images/not-a-channel/resume", http.StatusBadRequest)
	telemetryResponse(t, handler, http.MethodPost, "/vectors/99/resume", http.StatusBadRequest)
	require.Contains(t, string(telemetryResponse(t, handler, http.MethodPost, "/images/0/resume", http.StatusOK)), `"restoredKeys":1`)
	afterImages := manager.GetConfig()
	require.Contains(t, afterImages.ImagesUpstream[0].APIKeys, telemetryDisabledKey)
	require.Empty(t, afterImages.ImagesUpstream[0].DisabledAPIKeys)
	require.Len(t, afterImages.VectorsUpstream[0].DisabledAPIKeys, 1)
	require.Contains(t, string(telemetryResponse(t, handler, http.MethodPost, "/vectors/0/resume", http.StatusOK)), `"restoredKeys":1`)
	require.Contains(t, manager.GetConfig().VectorsUpstream[0].APIKeys, telemetryDisabledKey)
}

func telemetryResponse(t *testing.T, handler http.Handler, method, path string, wantStatus int) []byte {
	t.Helper()
	writer := httptest.NewRecorder()
	handler.ServeHTTP(writer, httptest.NewRequest(method, path, nil))
	require.Equalf(t, wantStatus, writer.Code, "%s %s: %s", method, path, writer.Body.String())
	return writer.Body.Bytes()
}

func newChannelTelemetryFixture(t *testing.T, imageStore metrics.PersistenceStore) (*config.ConfigManager, *scheduler.ChannelScheduler) {
	t.Helper()
	channel := func(baseURL, serviceType string) []config.UpstreamConfig {
		return []config.UpstreamConfig{{
			Name: strings.TrimPrefix(baseURL, "https://"), BaseURL: baseURL, ServiceType: serviceType, APIKeys: []string{telemetryActiveKey},
			HistoricalAPIKeys: []string{telemetryPastKey, telemetryDisabledKey, ""},
			DisabledAPIKeys:   []config.DisabledKeyInfo{{Key: telemetryDisabledKey, Reason: "authentication_error"}},
		}}
	}
	cfg := config.Config{
		ResponsesUpstream: channel("https://responses.example.test", "responses"),
		GeminiUpstream:    channel("https://gemini.example.test", "gemini"),
		ChatUpstream:      channel("https://chat.example.test", "openai"),
		ImagesUpstream:    channel(telemetryImagesBase, "openai"),
		VectorsUpstream:   channel(telemetryVectorsBase, "openai"),
	}
	path := filepath.Join(t.TempDir(), "config.json")
	data, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0600))
	manager, err := config.NewConfigManager(path, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	manager.CloseWatcher()
	images := metrics.NewMetricsManagerWithPersistence(100, 0.5, imageStore, "Images")
	messages, responses, gemini, chat := metrics.NewMetricsManager(), metrics.NewMetricsManager(), metrics.NewMetricsManager(), metrics.NewMetricsManager()
	for _, m := range []*metrics.MetricsManager{messages, responses, gemini, chat, images} {
		t.Cleanup(m.Stop)
	}
	sch := scheduler.NewChannelScheduler(manager, messages, responses, gemini, chat, images, session.NewTraceAffinityManager(), warmup.NewURLManager(5*time.Second, 3))
	t.Cleanup(sch.GetVectorsMetricsManager().Stop)
	t.Cleanup(sch.Stop)
	return manager, sch
}

type unavailableChannelTelemetryStore struct{ fakePersistenceStore }

func (*unavailableChannelTelemetryStore) QueryConsumptionPolicyDistribution(string, time.Time) (metrics.ConsumptionPolicyDistribution, error) {
	return nil, errors.New("fixture historical storage unavailable")
}
