package autopilot

import (
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
)

func TestManagerCollectionPersistsTheSLORollbackDecision(t *testing.T) {
	const channelUID = "channel-slo"
	const baseURL = "https://slo.example.com"
	const apiKey = "fixture-key"
	const threshold = 3
	cases := []struct {
		name    string
		enabled bool
	}{
		{"roll back after the configured threshold", true},
		{"leave routing active without opt-in", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfgManager, cleanup := createTestConfigManager(t, config.Config{
				Upstream: []config.UpstreamConfig{{
					ChannelUID: channelUID, BaseURL: baseURL, APIKeys: []string{apiKey}, ServiceType: "claude",
				}},
				AutopilotRouting: config.AutopilotRoutingConfig{
					SLORollback: config.SLORollbackConfig{Enabled: tc.enabled, ConsecutiveWindows: threshold},
				},
			})
			t.Cleanup(cleanup)
			db := newTestDB(t)
			store, err := NewProfileStoreWithDB(db)
			if err != nil {
				t.Fatal(err)
			}
			provider := newMockProvider(TimeWindowStats{}, KeyCircuitSnapshot{})
			metrics := NewMetricsAdapterManager(map[string]MetricsProvider{"messages": provider})
			manager, err := NewManager(store, metrics, cfgManager, ManagerConfig{QuietLogs: true})
			if err != nil {
				t.Fatal(err)
			}
			manager.advisor = NewTrustedRoutingAdvisorWithBackend(AdvisorStateActive, &mockBackend{})

			now := time.Now().UTC()
			buckets := makeBuckets(now.Add(-48*time.Hour), 2, 95, 200)
			buckets = append(buckets, makeBuckets(now.Add(-4*time.Hour), 2, 90, 200)...)
			buckets = append(buckets, makeBuckets(now.Add(-40*time.Minute), 2, 30, 200)...)
			endpointUID := GenerateEndpointUID(channelUID, baseURL, KeyHashFromAPIKey(apiKey))
			manager.qualityTrendDetector = NewQualityTrendDetector(buildTestStore(endpointUID, buckets))
			for range threshold - 1 {
				manager.collectAll()
			}
			if manager.advisor.State() != AdvisorStateActive || len(manager.advisorStore.ListRecent(10)) != 0 {
				t.Fatal("advisor rolled back before the required number of collections")
			}

			manager.collectAll()
			manager.collectAll()
			persisted, err := NewAdvisorDecisionStoreWithDB(db)
			if err != nil {
				t.Fatal(err)
			}
			checkSLORollbackDecision(t, manager.advisor.State(), persisted.ListRecent(10), channelUID, tc.enabled)
		})
	}
}

func checkSLORollbackDecision(t *testing.T, state AdvisorState, history []*AdvisorDecisionRecord, channelUID string, enabled bool) {
	t.Helper()
	if !enabled {
		if state != AdvisorStateActive || len(history) != 0 {
			t.Errorf("without opt-in, advisor state=%s decision history=%v", state, history)
		}
		return
	}
	if state != AdvisorStateRolledBack || len(history) != 1 {
		t.Fatalf("advisor state=%s decision count=%d, want one rollback", state, len(history))
	}
	decision := history[0]
	if decision.AdvisorUID != channelUID || decision.Mode != AdvisorStateRolledBack ||
		decision.Outcome != "rolled_back" || decision.Reason != "slo_regression" || !decision.Applied {
		t.Errorf("persisted SLO rollback decision = %+v", decision)
	}
}
