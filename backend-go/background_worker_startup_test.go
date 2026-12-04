package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/healthcheck"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/utils"
)

func TestDiscoveryStartupFinalizesPersistedTaskForRemovedChannel(t *testing.T) {
	app := newRouteTestApplication(t, false, "test")
	db := app.autopilotManager.ProfileStore().DB()
	store, err := autopilot.NewDiscoveryTaskStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	const removed = "fixture-channel-removed"
	if err := store.Start(removed, "fixture-account", "messages"); err != nil {
		t.Fatal(err)
	}
	app.startDiscoveryServices()
	if app.autoDiscoveryRunner == nil || app.newApiSyncService == nil {
		t.Fatal("discovery and subscription services were not initialized")
	}
	var status autopilot.DiscoveryStatus
	if err := db.QueryRow(`SELECT status FROM autopilot_discovery_tasks WHERE channel_uid = ?`, removed).Scan(&status); err != nil || status != autopilot.DiscoveryStatusFailed {
		t.Fatalf("removed channel persisted status = %q, error = %v; want failed", status, err)
	}
	if task := app.autoDiscoveryRunner.GetTask(removed); task != nil {
		t.Fatalf("removed channel was scheduled for discovery: %+v", task)
	}
}

func TestHealthCheckStartupRecordsImageProviderOutcomes(t *testing.T) {
	app := newRouteTestApplication(t, false, "test")
	app.cfgManager.CloseWatcher()
	app.startHealthChecks()
	app.startBalanceProbes()
	if app.healthCheckManager != nil || app.balanceProbeManager != nil {
		t.Fatal("health or balance worker initialized without persistence")
	}
	store, err := metrics.NewSQLiteStore(&metrics.SQLiteStoreConfig{DBPath: filepath.Join(t.TempDir(), "metrics.db")})
	if err != nil {
		t.Fatal(err)
	}
	app.metricsStore = store
	t.Cleanup(func() { _ = store.Close() })
	upstream := newWorkerHealthProvider(t)
	const healthy = "fixture-health-one"
	const failing = "fixture-failure-two"
	if err := app.cfgManager.AddImagesUpstream(config.UpstreamConfig{
		ChannelUID: "ch_fixture_images_health", BaseURL: upstream.URL, Name: "fixture-health",
		Status: "active", ServiceType: "openai",
		APIKeys: []string{healthy, failing},
	}); err != nil {
		t.Fatal(err)
	}

	app.startHealthChecks()
	t.Cleanup(app.healthCheckManager.Stop)
	cfg := app.cfgManager.GetConfig().ImagesUpstream[0]
	if cfg.ChannelUID == "" {
		t.Fatal("health fixture has no channel identity")
	}
	records := awaitWorkerHealthRecords(t, store, cfg.ChannelUID)
	if rec := records[utils.MaskAPIKey(healthy)]; rec.LastStatus != healthcheck.StatusOK || rec.ModelCount != 2 {
		t.Errorf("healthy provider record = %+v", rec)
	}
	if rec := records[utils.MaskAPIKey(failing)]; rec.LastStatus != healthcheck.StatusError || rec.ConsecutiveFailures != 1 {
		t.Errorf("failed provider record = %+v", rec)
	}
	assertHealthWorkerFailureLog(t, app, cfg.BaseURL, failing)
}

func newWorkerHealthProvider(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			t.Errorf("health check requested %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Header.Get("Authorization") {
		case "Bearer fixture-health-one":
			_, _ = io.WriteString(w, `{"data":[{"id":"fixture-image-1"},{"id":"fixture-image-2"}]}`)
		case "Bearer fixture-failure-two":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"message":"fixture provider unavailable"}}`)
		default:
			t.Error("health check used an unexpected provider credential")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func awaitWorkerHealthRecords(t *testing.T, store *metrics.SQLiteStore, channelUID string) map[string]metrics.KeyHealthRecord {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rows, err := store.GetKeyHealthForChannel("images", channelUID)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 2 {
			return map[string]metrics.KeyHealthRecord{rows[0].KeyMask: rows[0], rows[1].KeyMask: rows[1]}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("startup health check did not persist two provider outcomes")
	return nil
}

func assertHealthWorkerFailureLog(t *testing.T, app *application, url, key string) {
	t.Helper()
	metricsKey := metrics.GenerateMetricsIdentityKey(url, key, "openai")
	entries := app.channelScheduler.GetChannelLogStore(scheduler.ChannelKindImages).Get(metricsKey)
	if len(entries) != 1 {
		t.Fatalf("expected one health failure log, got %d", len(entries))
	}
	if log := entries[0]; log.RequestSource != metrics.RequestSourceHealthCheck || log.Success || strings.Contains(log.ErrorInfo, key) {
		t.Errorf("image health failure log = %+v", log)
	}
}
