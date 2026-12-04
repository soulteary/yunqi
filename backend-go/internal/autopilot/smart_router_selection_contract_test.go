package autopilot

import (
	"fmt"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestSmartRouterKeepsManualIntentWithinAvailableAndCapableRoutes(t *testing.T) {
	for _, tc := range []struct {
		name          string
		target        string
		wantReason    string
		wantFallbacks int
		wantHits      int
		wantPin       bool
	}{
		{"absent target", "removed-channel", "intent_target_missing", 0, 0, false},
		{"target lacks vision", "channel-standard", "intent_fallback", 1, 0, true},
		{"target can handle vision", "channel-premium", "intent_match", 0, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := baseTestConfig()
			cfg.Upstream = cfg.Upstream[:2]
			cfg.Upstream[0].ChannelUID = "channel-premium"
			cfg.Upstream[1].ChannelUID = "channel-standard"
			manager, cleanup := createTestConfigManager(t, cfg)
			t.Cleanup(cleanup)

			profiles := newTestProfileStore(t)
			require.NotNil(t, profiles)
			for i, upstream := range manager.GetConfig().Upstream {
				require.NoError(t, profiles.Upsert(&KeyEndpointProfile{
					EndpointUID: "endpoint-" + upstream.ChannelUID, ChannelUID: upstream.ChannelUID, ChannelKind: "messages",
					MetricsKey:  upstream.BaseURL + "|" + upstream.APIKeys[0],
					HealthState: HealthStateHealthy, SupportsVision: i == 0,
				}))
			}
			const model = "fixture-vision-intent"
			intents := createTestIntentStore(t)
			intent := &ManualRoutingIntent{
				IntentType: IntentTypeModelTrial, ChannelKind: "messages", ChannelUID: tc.target,
				Model: model, Effort: EffortHigh, TrafficPercent: 100, ExpiresAt: time.Now().Add(time.Hour),
			}
			require.NoError(t, intents.Create(intent))
			traces := createTestTraceStore(t)
			router := NewSmartRouter(profiles, intents, traces, manager)
			profile := &RequestProfile{
				ChannelKind: "messages", Operation: "completion", Model: model,
				VisionNeed: true, HasImage: true, IntentEffortPin: &IntentEffortPin{},
			}
			channels, upstreamFor := smartRouterFixtureChannels(manager.GetConfig().Upstream, []string{model, model})
			filter := router.CandidateFilterFor(profile)
			require.NotNil(t, filter)
			routes, err := filter(channels, upstreamFor, smartRouterFixtureAvailable)
			require.NoError(t, err)
			require.Len(t, routes, 1)
			require.Equal(t, "ch-premium", routes[0].Name)

			recent := traces.ListRecent(1)
			require.Len(t, recent, 1)
			require.NotEmpty(t, recent[0].GlobalFilterReasons[tc.wantReason])
			require.Equal(t, tc.wantFallbacks > 0, recent[0].FallbackUsed)
			stored := intents.Get(intent.IntentUID)
			require.NotNil(t, stored)
			require.Equal(t, tc.wantFallbacks, stored.TrialResult.FallbackCount)
			require.Equal(t, tc.wantHits, stored.TrialResult.HitCount)
			require.Equal(t, tc.wantPin, profile.IntentEffortPin.Set)
			if tc.wantPin {
				require.Equal(t, EffortHigh, profile.IntentEffortPin.Effort)
			} else {
				require.Empty(t, recent[0].ManualIntentUID)
			}
		})
	}
}

func TestSmartRouterAppliesLocalCandidatePolicyToAdvisorHints(t *testing.T) {
	for _, state := range []string{"active", "shadow"} {
		t.Run(state, func(t *testing.T) {
			cfg := baseTestConfig()
			cfg.Upstream = cfg.Upstream[:1]
			cfg.AutopilotRouting.TrustedRoutingAdvisor = config.TrustedRoutingAdvisorConfig{
				Enabled: true, Mode: "active", MinAdvisorConfidence: 0.75,
			}
			cfg.AutopilotRouting.LocalModelRouting = config.LocalModelRoutingConfig{
				Enabled: true, Mode: state, AllowLocalForTaskClasses: []string{string(TaskClassWorker)},
			}
			manager, cleanup := createTestConfigManager(t, cfg)
			t.Cleanup(cleanup)
			store := newTestLocalRuntimeStore(t)
			require.NoError(t, store.Upsert(&LocalModelRuntimeProfile{
				RuntimeUID: "local-healthy", Name: "healthy fixture", RuntimeType: RuntimeTypeOllama,
				Status: LocalRuntimeHealthy, BaseURL: "http://local-runtime.example.test", SupportsTools: true,
			}))
			require.NoError(t, store.Upsert(&LocalModelRuntimeProfile{
				RuntimeUID: "local-unknown", Name: "unknown fixture", RuntimeType: RuntimeTypeOllama,
				Status: LocalRuntimeUnknown, BaseURL: "http://local-runtime.example.test",
			}))
			decisions, err := NewAdvisorDecisionStoreWithDB(newTestDB(t))
			require.NoError(t, err)
			advisor := NewTrustedRoutingAdvisorWithBackend(AdvisorStateActive, &mockBackend{
				hint: &TrustedRoutingHint{TaskClass: TaskClassWorker, Confidence: 0.95, AllowLocalCandidate: true},
			})
			traces := createTestTraceStore(t)
			router := NewSmartRouter(nil, nil, traces, manager)
			router.SetAdvisor(advisor, decisions)
			router.SetLocalRuntimeStore(store)
			const model = "fixture-local-model"
			profile := &RequestProfile{ChannelKind: "messages", Model: model, TaskClass: TaskClassWorker, EstTokens: 12000}
			channels, upstreamFor := smartRouterFixtureChannels(manager.GetConfig().Upstream, []string{model})
			result, err := router.executeFilter(channels, upstreamFor, smartRouterFixtureAvailable, profile,
				DefaultTaskWeights()[TaskClassWorker], nil, RoutingModeAuto, traces, nil, nil, nil)
			require.NoError(t, err)
			require.Len(t, result, 1)
			require.Equal(t, "ch-premium", result[0].Name)

			recent := traces.ListRecent(1)
			require.Len(t, recent, 1)
			var local []string
			for _, candidate := range recent[0].Candidates {
				if candidate.OriginTier == string(OriginTierLocal) {
					local = append(local, candidate.ChannelUID)
				}
			}
			if state == "active" {
				require.Equal(t, []string{"local-healthy"}, local)
			} else {
				require.Empty(t, local)
			}
			records := decisions.ListRecent(1)
			require.Len(t, records, 1)
			require.True(t, records[0].Applied)
		})
	}
}

func TestSmartRouterReportsComparablePlanCostsAndMissingCatalogEvidence(t *testing.T) {
	const planURL = "https://ark.cn-beijing.volces.com/api/plan"
	manager, cleanup := createTestConfigManager(t, config.Config{
		Upstream: []config.UpstreamConfig{
			{AccountUID: "account-plan", ChannelUID: "channel-plan-priced", Name: "priced", BaseURL: planURL, ProviderID: "volcengine", ServiceType: "claude", Status: "active", AutoManaged: true, APIKeyConfigs: []config.APIKeyConfig{{CredentialUID: "credential-plan", BaseURL: planURL}}},
			{AccountUID: "account-plan", ChannelUID: "channel-plan-unknown", Name: "unknown", BaseURL: planURL, ProviderID: "volcengine", ServiceType: "claude", Status: "active", AutoManaged: true, APIKeyConfigs: []config.APIKeyConfig{{CredentialUID: "credential-plan", BaseURL: planURL}}},
			{ChannelUID: "channel-deduction", Name: "deduction", BaseURL: "https://cp.compshare.cn", ProviderID: "compshare", ServiceType: "claude", Status: "active", APIKeys: []string{"deduction-fixture-key"}},
		},
		ManagedAccounts: []config.ManagedAccountConfig{{
			AccountUID: "account-plan", Name: "plan fixture", ProviderID: "volcengine",
			Credentials: []config.ManagedAccountCredential{{
				CredentialUID: "credential-plan", APIKey: "plan-fixture-key",
				VolcengineAccessKey: &config.VolcengineAccessKeyPair{
					AccessKeyID: "fixture-id", SecretAccessKey: "fixture-secret", Plan: "agent_plan", PlanStatus: "Running",
				},
			}},
		}},
	})
	t.Cleanup(cleanup)
	traces := createTestTraceStore(t)
	router := NewSmartRouter(nil, nil, traces, manager)
	router.now = func() time.Time { return time.Date(2026, 9, 20, 4, 0, 0, 0, time.UTC) }
	const pricedModel = "deepseek-v4.1-flash"
	const unknownModel = "uncatalogued-model"
	const deductionModel = "deepseek-v4-flash"
	upstreams := manager.GetConfig().Upstream
	channels, upstreamFor := smartRouterFixtureChannels(upstreams, []string{pricedModel, unknownModel, deductionModel})
	profile := &RequestProfile{ChannelKind: "messages", Model: pricedModel, TaskClass: TaskClassWorker, EstTokens: 100000}
	result, err := router.executeFilter(channels, upstreamFor, smartRouterFixtureAvailable, profile,
		DefaultTaskWeights()[TaskClassWorker], nil, RoutingModeAuto, traces, nil, nil, nil)
	require.NoError(t, err)
	require.Len(t, result, 3)
	recent := traces.ListRecent(1)
	require.Len(t, recent, 1)
	byModel := make(map[string]RoutingCandidate)
	for _, candidate := range recent[0].Candidates {
		byModel[candidate.ActualModel] = candidate
	}
	require.Len(t, byModel, 3)
	require.EqualValues(t, 13, byModel[pricedModel].AFPEstimated)
	require.Equal(t, "exact", byModel[pricedModel].AFPConfidence)
	require.NotEmpty(t, byModel[pricedModel].AFPPromotion)
	require.Regexp(t, `^vp_[0-9a-f]{12}$`, byModel[pricedModel].AFPScope)
	require.Equal(t, "afp_data_unavailable", byModel[unknownModel].AFPBypassReason)
	require.Empty(t, byModel[unknownModel].AFPScope)
	require.Empty(t, byModel[deductionModel].AFPBypassReason)
}

func TestSmartRouterPreviewSelectsOnlyTheRequestedProtocol(t *testing.T) {
	channel := func(kind, serviceType string) []config.UpstreamConfig {
		return []config.UpstreamConfig{{
			ChannelUID: "channel-" + kind, Name: kind, BaseURL: "https://" + kind + ".example.test",
			APIKeys: []string{"fixture-key-" + kind}, ServiceType: serviceType, SupportedModels: []string{"fixture-model"},
		}}
	}
	manager, cleanup := createTestConfigManager(t, config.Config{
		Upstream: channel("messages", "claude"), ResponsesUpstream: channel("responses", "responses"),
		GeminiUpstream: channel("gemini", "gemini"), ChatUpstream: channel("chat", "openai"),
		ImagesUpstream: channel("images", "openai"), VectorsUpstream: channel("vectors", "openai"),
	})
	t.Cleanup(cleanup)
	traces := createTestTraceStore(t)
	router := NewSmartRouter(nil, nil, traces, manager)
	for _, kind := range []string{"messages", "responses", "gemini", "chat", "images", "vectors"} {
		t.Run(kind, func(t *testing.T) {
			plan := router.BuildPlanWithOptions(&RequestProfile{ChannelKind: kind, Model: "fixture-model"}, BuildPlanOptions{})
			require.Equal(t, RoutingModeDryRun, plan.Mode)
			require.Equal(t, "channel-"+kind, plan.SelectedChannelUID)
			require.Equal(t, "fixture-model", plan.SelectedModel)
			require.Len(t, plan.Candidates, 1)
			require.Equal(t, plan.SelectedChannelUID, plan.Candidates[0].ChannelUID)
			require.True(t, plan.Candidates[0].Selected)
		})
	}
	require.Empty(t, traces.ListRecent(10))
}

func TestSmartRouterDryRunBoundsCredentialRowsWithoutChangingSelection(t *testing.T) {
	cfg := baseTestConfig()
	cfg.Upstream = cfg.Upstream[:1]
	cfg.Upstream[0].ChannelUID = "channel-many-credentials"
	cfg.Upstream[0].APIKeys = nil
	for i := 0; i < 50; i++ {
		cfg.Upstream[0].APIKeys = append(cfg.Upstream[0].APIKeys, fmt.Sprintf("fixture-key-%03d", i))
	}
	manager, cleanup := createTestConfigManager(t, cfg)
	t.Cleanup(cleanup)
	traces := createTestTraceStore(t)
	router := NewSmartRouter(nil, nil, traces, manager)
	plan := router.BuildPlan(&RequestProfile{ChannelKind: "messages", Model: "fixture-model"})
	require.Equal(t, "channel-many-credentials", plan.SelectedChannelUID)
	require.Len(t, plan.Candidates, 5)
	require.Contains(t, plan.SortReasons, "candidates_truncated_45")
	for _, candidate := range plan.Candidates {
		require.True(t, candidate.Selected)
		require.Equal(t, plan.SelectedChannelUID, candidate.ChannelUID)
	}
	recent := traces.ListRecent(1)
	require.Len(t, recent, 1)
	require.Equal(t, "dry_run", recent[0].Source)
	require.Equal(t, 50, recent[0].CandidatesBefore)
	require.Equal(t, 50, recent[0].CandidatesAfter)
	require.Len(t, recent[0].Candidates, 5)
	require.Equal(t, plan.SelectedChannelUID, recent[0].SelectedChannelUID)
}

func smartRouterFixtureChannels(upstreams []config.UpstreamConfig, models []string) ([]scheduler.ChannelInfo, func(scheduler.ChannelInfo) *config.UpstreamConfig) {
	channels := make([]scheduler.ChannelInfo, 0, len(upstreams))
	for i, upstream := range upstreams {
		channels = append(channels, scheduler.ChannelInfo{
			Index: i, Name: upstream.Name, Status: "active", ActualModel: models[i],
		})
	}
	return channels, func(channel scheduler.ChannelInfo) *config.UpstreamConfig {
		return &upstreams[channel.Index]
	}
}

func smartRouterFixtureAvailable(_ scheduler.ChannelInfo, upstream *config.UpstreamConfig) bool {
	return len(upstream.APIKeys) > 0
}
