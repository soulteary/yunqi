package autopilot

import (
	"database/sql"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestDiscoveryMaintenanceRemovesOnlyExpiredFinishedTasks(t *testing.T) {
	store := newTestDiscoveryTaskStore(t)
	synctest.Test(t, func(t *testing.T) {
		runner := NewAutoDiscoveryRunner(nil, nil)
		runner.SetTaskStore(store)
		defer runner.Stop()
		startDiscoveryRetentionFixture(t, store)
		synctest.Wait()

		time.Sleep(30*time.Minute - time.Second)
		assertDiscoveryTaskStatus(t, store.db, "expired-complete", DiscoveryStatusDone)
		time.Sleep(time.Second)
		synctest.Wait()
		assertDiscoveryTaskStatus(t, store.db, "expired-complete", "")
		assertDiscoveryTaskStatus(t, store.db, "expired-failed", "")
		assertDiscoveryTaskStatus(t, store.db, "recent-complete", DiscoveryStatusDone)
		assertDiscoveryTaskStatus(t, store.db, "unfinished", DiscoveryStatusRunning)

		runner.Stop()
		synctest.Wait()
		time.Sleep(25 * time.Hour)
		assertDiscoveryTaskStatus(t, store.db, "recent-complete", DiscoveryStatusDone)
	})
}

func startDiscoveryRetentionFixture(t *testing.T, store *DiscoveryTaskStore) {
	t.Helper()
	for _, entry := range []struct {
		uid    string
		status DiscoveryStatus
		old    bool
	}{
		{"expired-complete", DiscoveryStatusDone, true},
		{"expired-failed", DiscoveryStatusFailed, true},
		{"recent-complete", DiscoveryStatusDone, false},
		{"unfinished", DiscoveryStatusRunning, true},
	} {
		if err := store.Start(entry.uid, "fixture-account", "messages"); err != nil {
			t.Fatal(err)
		}
		if entry.status == DiscoveryStatusRunning {
			if _, err := store.db.Exec(`UPDATE autopilot_discovery_tasks SET started_at = ? WHERE channel_uid = ?`,
				time.Now().Add(-25*time.Hour).UnixMilli(), entry.uid); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := store.Finish(entry.uid, entry.status, ""); err != nil {
			t.Fatal(err)
		}
		if entry.old {
			_, err := store.db.Exec(`UPDATE autopilot_discovery_tasks SET finished_at = ? WHERE channel_uid = ?`,
				time.Now().Add(-25*time.Hour).UnixMilli(), entry.uid)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

func assertDiscoveryTaskStatus(t *testing.T, db *sql.DB, uid string, want DiscoveryStatus) {
	t.Helper()
	var status DiscoveryStatus
	err := db.QueryRow(`SELECT status FROM autopilot_discovery_tasks WHERE channel_uid = ?`, uid).Scan(&status)
	if want == "" && errors.Is(err, sql.ErrNoRows) {
		return
	}
	if err != nil || status != want {
		t.Errorf("task %q status = %q, error = %v; want %q", uid, status, err, want)
	}
}

func TestDiscoveryMaintenanceReconcilesModelsOnFirstScan(t *testing.T) {
	db := newTestDB(t)
	profiles, err := NewProfileStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := NewDiscoveryTaskStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	models, err := NewModelProfileStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	const channel = "maintenance-channel"
	cfg := setupRefreshConfigManager(t, channel, "fixture-account", "http://127.0.0.1:1")
	t.Cleanup(func() { _ = cfg.Close() })

	synctest.Test(t, func(t *testing.T) {
		runner := NewAutoDiscoveryRunner(profiles, nil)
		runner.ModelProfileStore = models
		runner.SetTaskStore(tasks)
		defer runner.Stop()
		seedDiscoveryReconciliationFixture(t, profiles, models, channel)
		// The scheduled scan can reconcile stored models while a discovery is already running.
		started := time.Now().Add(-time.Minute)
		pending := &DiscoveryTask{ChannelUID: channel, Status: DiscoveryStatusRunning, StartedAt: &started}
		runner.tasks[channel] = pending
		runner.StartModelRefreshLoop(cfg)
		synctest.Wait()
		time.Sleep(modelListRefreshInitialDelay - time.Second)
		assertDiscoveryModelNames(t, models, channel, "current", "removed", "unknown-list")
		time.Sleep(time.Second)
		synctest.Wait()
		assertDiscoveryModelNames(t, models, channel, "current", "unknown-list")

		time.Sleep(modelListRefreshScanInterval)
		synctest.Wait()
		if task := runner.GetTask(channel); task == nil || task.Status != DiscoveryStatusRunning ||
			task.StartedAt == nil || !task.StartedAt.Equal(started) {
			t.Fatalf("scheduled scan changed the pending discovery: %+v", task)
		}
		assertDiscoveryModelNames(t, models, channel, "current", "unknown-list")
	})
}

func seedDiscoveryReconciliationFixture(t *testing.T, profiles *ProfileStore, models *ModelProfileStore, channel string) {
	t.Helper()
	for _, profile := range []*KeyEndpointProfile{
		{EndpointUID: "known-models", ChannelUID: channel, MetricsKey: "known-key", AvailableModels: []string{"current"}},
		{EndpointUID: "unknown-models", ChannelUID: channel, MetricsKey: "unknown-key"},
	} {
		if err := profiles.Upsert(profile); err != nil {
			t.Fatal(err)
		}
	}
	for _, profile := range []*ModelProfile{
		{ChannelUID: channel, ChannelKind: "messages", MetricsKey: "known-key", ModelID: "current"},
		{ChannelUID: channel, ChannelKind: "messages", MetricsKey: "known-key", ModelID: "removed"},
		{ChannelUID: channel, ChannelKind: "messages", MetricsKey: "unknown-key", ModelID: "unknown-list"},
	} {
		if err := models.Upsert(profile); err != nil {
			t.Fatal(err)
		}
	}
}

func assertDiscoveryModelNames(t *testing.T, store *ModelProfileStore, channel string, want ...string) {
	t.Helper()
	var names []string
	for _, profile := range store.ListByChannel(channel) {
		names = append(names, profile.ModelID)
	}
	slices.Sort(names)
	if !slices.Equal(names, want) {
		t.Errorf("reconciled model names = %v; want %v", names, want)
	}
}
