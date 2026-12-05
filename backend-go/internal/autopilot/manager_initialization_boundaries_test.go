package autopilot

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestAutopilotManagerReportsOnlyTheFailingStoreSchema(t *testing.T) {
	manager, err := NewManager(&ProfileStore{}, nil, nil, ManagerConfig{})
	require.Nil(t, manager)
	require.ErrorContains(t, err, "ProfileStore.DB()")
	for _, test := range []struct{ table, store string }{
		{"autopilot_subscriptions", "SubscriptionStore"},
		{"autopilot_local_runtimes", "LocalRuntimeStore"},
		{"manual_routing_intents", "ManualIntentStore"},
		{"autopilot_local_task_templates", "LocalTaskTemplateStore"},
		{"autopilot_advisor_decisions", "AdvisorDecisionStore"},
		{"profile_changelog", "ProfileChangelogStore"},
		{"autopilot_model_profiles", "ModelProfileStore"},
	} {
		t.Run(test.store, func(t *testing.T) {
			db := newTestDB(t)
			profiles, err := NewProfileStoreWithDB(db)
			require.NoError(t, err)
			_, err = db.Exec("CREATE TABLE " + test.table + " (fixture_only INTEGER)")
			require.NoError(t, err)
			manager, err := NewManager(profiles, nil, nil, ManagerConfig{})
			require.Nil(t, manager)
			require.ErrorContains(t, err, "[Autopilot-NewManager]")
			require.ErrorContains(t, err, test.store)
			require.NoError(t, db.Ping())
		})
	}
}

func TestAutopilotManagerWaitsForOptionalWorkersAndFlushesOnStop(t *testing.T) {
	cfg, cleanup := createTestConfigManager(t, config.Config{})
	t.Cleanup(cleanup)
	synctest.Test(t, func(t *testing.T) {
		db := newTestDB(t)
		store, err := NewProfileStoreWithDB(db)
		require.NoError(t, err)
		manager, err := NewManager(store, nil, cfg, ManagerConfig{})
		require.NoError(t, err)
		defer func() { require.NoError(t, manager.Close()) }()
		require.Equal(t, 5*time.Minute, manager.cfg.WorkerInterval)
		require.NotNil(t, manager.TimeBucketStore())
		require.NotNil(t, manager.TaskTemplateStore())
		require.NotNil(t, manager.AdvisorDecisionStore())
		require.NotNil(t, manager.Advisor())

		var started atomic.Int32
		refresh := NewSubscriptionRefreshWorker(manager.SubscriptionStore(), nil, SubscriptionRefreshWorkerConfig{
			RefreshInterval: 10 * time.Minute, QuietLogs: true,
		}, func() bool {
			started.Add(1)
			return false
		})
		probe := NewProbeWorker(store, ProbeWorkerConfig{ScanInterval: time.Hour, QuietLogs: true})
		manager.SetSubscriptionRefreshWorker(refresh)
		manager.SetProbeWorker(probe)
		require.Same(t, refresh, manager.SubscriptionRefreshWorker())
		require.Same(t, probe, manager.ProbeWorker())
		manager.StartWorker(t.Context())
		synctest.Wait()
		require.NotNil(t, probe.cancel)
		require.EqualValues(t, 1, started.Load())

		time.Sleep(10 * time.Minute)
		synctest.Wait()
		require.EqualValues(t, 2, started.Load())
		require.NoError(t, store.Upsert(&KeyEndpointProfile{EndpointUID: "fixture-pending", ChannelUID: "fixture-channel", ChannelKind: "messages"}))
		manager.Stop()
		synctest.Wait()
		reloaded, err := NewProfileStoreWithDB(db)
		require.NoError(t, err)
		require.NotNil(t, reloaded.Get("fixture-pending"))

		time.Sleep(20 * time.Minute)
		synctest.Wait()
		require.EqualValues(t, 2, started.Load())
	})
}
