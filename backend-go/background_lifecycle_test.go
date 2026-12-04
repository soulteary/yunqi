package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/conversation"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/ratelimit"
	"github.com/stretchr/testify/require"
)

func TestApplicationBackgroundLifecycleFlushesLocalState(t *testing.T) {
	app := newRouteTestApplication(t, false, "test")
	// The fixture owns its Autopilot manager; this case exercises local workers.
	app.autopilotManager = nil
	dir := t.TempDir()
	app.paths.PresetCacheDir = filepath.Join(dir, "presets")
	app.paths.ConversationStatePath = filepath.Join(dir, "conversations.json")
	app.envCfg.PresetUpdateEnabled = true
	app.envCfg.PresetUpdateIntervalMinutes = 60
	t.Setenv("PRESET_TRUSTED_ED25519_KEYS", "")
	t.Setenv("PRESET_SOURCE_MAX_AGE", "2h")
	t.Setenv("PRESET_SOURCE_FUTURE_SKEW", "10m")

	store, err := metrics.NewSQLiteStore(&metrics.SQLiteStoreConfig{
		DBPath: filepath.Join(dir, "metrics.db"), RetentionDays: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	app.metricsStore = store
	app.rateLimitManager = ratelimit.NewManager()
	app.scheduledRecoveryStop = make(chan struct{})
	app.initConversations()
	t.Cleanup(app.overrideManager.Stop)
	app.startPresetUpdater()
	app.startHealthChecks()
	app.startBalanceProbes()
	app.channelScheduler.Start()

	stopped := false
	defer func() {
		if !stopped {
			app.stopBackgroundTasks()
		}
	}()
	if status := app.presetUpdater.Status(); !status.Running || status.Source != "embedded" || status.NextCheckAt == nil {
		t.Fatalf("preset updater did not start with embedded data: %+v", status)
	}
	if app.healthCheckManager == nil || app.balanceProbeManager == nil {
		t.Fatal("persistent metrics did not enable health and balance workers")
	}
	count, err := store.GetRecordCount()
	require.NoError(t, err)
	require.Zero(t, count)
	app.conversationTracker.Track("chat", "fixture-user", "model", 0, "primary", "session", "latest turn", 1, "main")

	app.stopBackgroundTasks()
	stopped = true
	if after := app.presetUpdater.Status(); after.Running || after.NextCheckAt != nil {
		t.Fatalf("preset updater still scheduled work after shutdown: %+v", after)
	}
	if _, err := store.GetRecordCount(); err == nil {
		t.Fatal("metrics database is still open after shutdown")
	}
	select {
	case <-app.scheduledRecoveryStop:
	default:
		t.Fatal("scheduled recovery did not receive shutdown")
	}

	restored := conversation.NewConversationTracker(time.Hour, 2*time.Hour, app.paths.ConversationStatePath)
	defer restored.Stop()
	if persisted, ok := restored.GetConversation("session"); !ok || persisted.LastUserMessage != "latest turn" {
		t.Fatalf("conversation was not flushed before shutdown: %+v", persisted)
	}
}

func TestApplicationBackgroundDiscoveryUsesConfiguredStores(t *testing.T) {
	app := newRouteTestApplication(t, false, "test")
	app.startAutopilotWorkers()
	app.startDiscoveryServices()

	if app.autoDiscoveryRunner == nil || app.newApiSyncService == nil {
		t.Fatal("discovery and subscription workers were not initialized")
	}
	if app.autoDiscoveryRunner.ModelProfileStore != app.autopilotManager.ModelProfileStore() {
		t.Fatal("discovery did not receive the Autopilot model profile store")
	}
}
