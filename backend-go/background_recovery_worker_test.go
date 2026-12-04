package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
)

func TestScheduledRecoveryWorkerRestoresKeysAtTheirDueTimes(t *testing.T) {
	start := scheduledRecoveryClockStart()
	app := newScheduledRecoveryWorkerFixture(t, start, start.Add(90*time.Second))
	synctest.Test(t, func(t *testing.T) {
		slot := scheduler.NextScheduledRecoveryTimeUTC(start)
		app.startScheduledRecovery()
		stop := sync.OnceFunc(func() { close(app.scheduledRecoveryStop) })
		defer stop()
		synctest.Wait()
		assertScheduledRecoveryCheckpoint(t, app, start)
		assertScheduledRecoveryKeys(t, app)

		time.Sleep(time.Until(slot))
		synctest.Wait()
		assertScheduledRecoveryCheckpoint(t, app, slot)
		assertScheduledRecoveryKeys(t, app, "fixture-legacy")

		time.Sleep(time.Until(start.Add(2*time.Minute - time.Second)))
		synctest.Wait()
		assertScheduledRecoveryKeys(t, app, "fixture-legacy")
		time.Sleep(time.Second)
		synctest.Wait()
		assertScheduledRecoveryCheckpoint(t, app, start.Add(2*time.Minute))
		assertScheduledRecoveryKeys(t, app, "fixture-future", "fixture-legacy")

		stop()
		synctest.Wait()
		time.Sleep(3 * time.Minute)
		assertScheduledRecoveryCheckpoint(t, app, start.Add(2*time.Minute))
	})
}

func TestScheduledRecoveryWorkerCatchesUpMissedSlotOnStartup(t *testing.T) {
	start := scheduledRecoveryClockStart().Add(2 * time.Minute)
	app := newScheduledRecoveryWorkerFixture(t, start, start.Add(time.Hour))
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(2 * time.Minute)
		slot := scheduler.LastScheduledRecoveryTimeUTC(start)
		if err := saveScheduledRecoveryLastCheck(app.paths.ScheduledRecoveryStatePath, slot.Add(-time.Second)); err != nil {
			t.Fatal(err)
		}
		app.startScheduledRecovery()
		defer close(app.scheduledRecoveryStop)
		synctest.Wait()
		assertScheduledRecoveryCheckpoint(t, app, start)
		assertScheduledRecoveryKeys(t, app, "fixture-legacy")
	})
}

func scheduledRecoveryClockStart() time.Time {
	// The clock inside a synctest bubble starts here. Open the ConfigManager
	// outside the bubble so its filesystem watcher uses the real clock.
	return time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)
}

func newScheduledRecoveryWorkerFixture(t *testing.T, now, future time.Time) *application {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	cfg := config.Config{Upstream: []config.UpstreamConfig{{
		Name: "recovery-fixture", BaseURL: "http://127.0.0.1:1", ServiceType: "claude",
		Status: "suspended", SuspensionSource: config.SuspensionSourceAutoNoKeys,
		DisabledAPIKeys: []config.DisabledKeyInfo{
			{Key: "fixture-legacy", Reason: "insufficient_quota", DisabledAt: now.Add(-2 * time.Hour).Format(time.RFC3339)},
			{Key: "fixture-future", Reason: "insufficient_balance", DisabledAt: now.Add(-2 * time.Hour).Format(time.RFC3339), RecoverAt: future.Format(time.RFC3339)},
		},
	}}}
	contents, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal(err)
	}
	manager, err := config.NewConfigManager(path, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	manager.CloseWatcher()
	records := metrics.NewMetricsManager()
	t.Cleanup(records.Stop)
	router := scheduler.NewChannelScheduler(manager, records, nil, nil, nil, nil, nil, nil)
	t.Cleanup(router.GetVectorsMetricsManager().Stop)
	t.Cleanup(router.Stop)
	return &application{
		paths:            runtimePaths{ScheduledRecoveryStatePath: filepath.Join(dir, "recovery.json")},
		cfgManager:       manager,
		channelScheduler: router,
	}
}

func assertScheduledRecoveryCheckpoint(t *testing.T, app *application, want time.Time) {
	t.Helper()
	checkpoint, err := loadScheduledRecoveryLastCheck(app.paths.ScheduledRecoveryStatePath)
	if err != nil || !checkpoint.Equal(want) {
		t.Errorf("recovery checkpoint = %s, error = %v; want %s", checkpoint, err, want)
	}
}

func assertScheduledRecoveryKeys(t *testing.T, app *application, want ...string) {
	t.Helper()
	upstream := app.cfgManager.GetConfig().Upstream[0]
	keys := slices.Clone(upstream.APIKeys)
	slices.Sort(keys)
	if !slices.Equal(keys, want) || len(upstream.DisabledAPIKeys) != 2-len(want) {
		t.Errorf("active keys = %v with %d disabled; want active %v and %d disabled", keys, len(upstream.DisabledAPIKeys), want, 2-len(want))
	}
	status := "active"
	if len(want) == 0 {
		status = "suspended"
	}
	if upstream.Status != status {
		t.Errorf("channel status = %s; want %s", upstream.Status, status)
	}
}
