package autopilot

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestSmartRouterRecordsAdvisorDecisionsAndFallsBackFromQualityFloor(t *testing.T) {
	for _, tc := range []struct {
		name         string
		mode         string
		state        AdvisorState
		backendError error
		wantApplied  bool
		wantRoutes   []string
	}{
		{name: "shadow observes", mode: "shadow", state: AdvisorStateShadow, wantRoutes: []string{"standard", "economy"}},
		{name: "active floor leaves no matching route", mode: "active", state: AdvisorStateActive, wantApplied: true, wantRoutes: []string{"standard", "economy"}},
		{name: "backend error preserves routes", mode: "active", state: AdvisorStateActive, backendError: errors.New("advisor unavailable"), wantRoutes: []string{"standard", "economy"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := baseTestConfig()
			cfg.Upstream = cfg.Upstream[:2]
			cfg.AutopilotRouting.TrustedRoutingAdvisor = config.TrustedRoutingAdvisorConfig{
				Enabled: true, Mode: tc.mode, MinAdvisorConfidence: 0.75,
			}
			manager, cleanup := createTestConfigManager(t, cfg)
			t.Cleanup(cleanup)

			db, err := sql.Open("sqlite", ":memory:")
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			decisions, err := NewAdvisorDecisionStoreWithDB(db)
			require.NoError(t, err)
			advisor := NewTrustedRoutingAdvisorWithBackend(tc.state, &mockBackend{
				err:  tc.backendError,
				hint: &TrustedRoutingHint{TaskClass: TaskClassWorker, ComplexityTier: "routine", SuggestedMinQualityTier: QualityTierHigh, Confidence: 0.95},
			})
			traces := createTestTraceStore(t)
			router := NewSmartRouter(nil, nil, traces, manager)
			router.SetAdvisor(advisor, decisions)

			profile := &RequestProfile{ChannelKind: "messages", Operation: "completion", Model: "fixture-standard-model", TaskClass: TaskClassWorker, EstTokens: 1500, PromptHash: "fixture-prompt-hash"}
			channels := []scheduler.ChannelInfo{
				{Index: 0, Name: "standard", ActualModel: "fixture-standard-model"},
				{Index: 1, Name: "economy", ActualModel: "fixture-economy-model"},
				{Index: 2, Name: "missing"},
			}
			upstreams := manager.GetConfig().Upstream
			upstreamFor := func(channel scheduler.ChannelInfo) *config.UpstreamConfig {
				if channel.Index >= len(upstreams) {
					return nil
				}
				return &upstreams[channel.Index]
			}
			var recordedTrace string
			routes, err := router.executeFilter(channels, upstreamFor, func(scheduler.ChannelInfo, *config.UpstreamConfig) bool { return true },
				profile, DefaultTaskWeights()[TaskClassWorker], nil, RoutingModeActive, traces, nil, nil,
				func(uid string) { recordedTrace = uid })
			require.NoError(t, err)
			names := make([]string, 0, len(routes))
			for _, route := range routes {
				names = append(names, route.Name)
			}
			require.ElementsMatch(t, tc.wantRoutes, names)

			recentDecisions := decisions.ListRecent(10)
			require.Len(t, recentDecisions, 1)
			decision := recentDecisions[0]
			require.Equal(t, tc.state, decision.Mode)
			require.Equal(t, tc.wantApplied, decision.Applied)
			require.Equal(t, "1-10k", decision.InputTokenBucket)
			require.Empty(t, decision.PromptHash)
			var storedHash string
			require.NoError(t, db.QueryRow(`SELECT prompt_hash FROM autopilot_advisor_decisions WHERE decision_uid = ?`, decision.DecisionUID).Scan(&storedHash))
			require.Equal(t, profile.PromptHash, storedHash)
			require.NotEmpty(t, recordedTrace)
			recentTraces := traces.ListRecent(10)
			require.Len(t, recentTraces, 1)
			trace := recentTraces[0]
			require.Equal(t, recordedTrace, trace.TraceUID)
			require.Equal(t, decision.DecisionUID, trace.AdvisorDecisionUID)
			require.Equal(t, []string{"missing: missing_upstream"}, trace.GlobalFilterReasons["candidate_pre_filter"])
			if tc.wantApplied {
				require.NotEmpty(t, trace.GlobalFilterReasons["advisor_min_quality_tier"])
				require.Len(t, trace.GlobalFilterReasons["auto_hard_constraints"], 2)
				require.True(t, trace.FallbackUsed)
			} else {
				require.Empty(t, trace.GlobalFilterReasons["advisor_min_quality_tier"])
				require.False(t, trace.FallbackUsed)
			}
		})
	}
}
