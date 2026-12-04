package autopilot

import (
	"encoding/json"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestEndpointPolicyTraceReportsMappedBindingAndEffort(t *testing.T) {
	const (
		channel    = "ch-observed-route"
		baseURL    = "https://observed-route.invalid"
		unknownURL = "https://unknown-route.invalid"
		apiKey     = "sk-fixture-private-route-key"
		model      = "claude-sonnet-5"
		mapped     = "glm-5.2"
	)
	store := newTestProfileStore(t)
	keyHash := KeyHashFromAPIKey(apiKey)
	uid := GenerateEndpointUID(channel, baseURL, keyHash)
	metricsKey := computeMetricsIdentityKey(baseURL, apiKey, "claude")
	require.NoError(t, store.Upsert(&KeyEndpointProfile{
		ChannelUID: channel, ChannelKind: "messages", ServiceType: "claude", EndpointUID: uid,
		BaseURL: baseURL, KeyHash: keyHash, KeyMask: maskKeyForDisplay(apiKey), MetricsKey: metricsKey,
		HealthState: HealthStateHealthy, AvailableModels: []string{mapped}, SuccessRate15m: 1, P95LatencyMs: 20,
	}))
	resolver := newTestResolver(t, []ModelProfile{{
		ChannelUID: channel, ChannelKind: "messages", ServiceType: "claude", MetricsKey: metricsKey, ModelID: mapped,
		ModelFamily: ModelFamilyGLM, QualityTier: QualityTierHigh, ProbeSuccess: true, ContextTokens: 1_000_000,
		SupportsEffortControl: true, SupportedEffortLevels: []EffortLevel{EffortHigh},
	}})
	cfg := config.DefaultAutopilotRoutingConfig()
	cfg.ModelMapping.AutoResolve = true
	req := &RequestProfile{Model: model, ChannelKind: "messages", ClientEffort: EffortHigh, ClientEffortExplicit: true}
	for _, tt := range []struct {
		mode      RoutingMode
		traceMode string
		reordered bool
	}{
		{RoutingModeDryRun, "shadow", false},
		{RoutingModeActive, "active", true},
	} {
		t.Run(string(tt.mode), func(t *testing.T) {
			traceStore := &TraceStore{}
			policy := BuildEndpointPolicy(EndpointPolicyDeps{
				ProfileStore: store, ModelResolver: resolver, TraceStore: traceStore,
				GetRoutingCfg: func() config.AutopilotRoutingConfig { return cfg },
			}, req, tt.mode)
			// The transport may choose a binding before optional scoring callbacks run.
			target, reason := policy.ResolvedTargetForBinding(channel, baseURL, apiKey)
			require.Empty(t, reason)
			require.NotNil(t, target)
			require.Equal(t, mapped, target.Model)
			require.Equal(t, EffortHigh, target.Effort)
			require.True(t, target.EffortDecided)
			cached, reason := policy.ResolvedTargetByEndpointUID(uid)
			require.Empty(t, reason)
			require.Equal(t, target, cached)

			urls := []string{unknownURL, baseURL}
			sorted, _ := policy.SortURLs(urls)
			if tt.reordered {
				require.Equal(t, []string{baseURL, unknownURL}, sorted)
			} else {
				require.Equal(t, urls, sorted)
			}
			require.Equal(t, []string{unknownURL, baseURL}, urls)
			keys, keyCandidates := policy.SortKeys(baseURL, []string{apiKey})
			require.Equal(t, []string{apiKey}, keys)
			require.Len(t, keyCandidates, 1)
			require.Equal(t, uid, keyCandidates[0].EndpointUID)
			require.Equal(t, mapped, policy.ResolvedModelByEndpointUID(uid))
			require.Equal(t, []string{apiKey}, policy.FilterKeyBindings(channel, baseURL, []string{apiKey}))
			actual, _ := policy.SortKeyBindings(channel, baseURL, []string{apiKey})
			baseline, _ := policy.SortKeyBindingsBaseline(channel, baseURL, []string{apiKey})
			require.Equal(t, []string{apiKey}, actual)
			require.Equal(t, actual, baseline)

			traces := traceStore.ListRecent(0)
			require.Len(t, traces, 2)
			require.Equal(t, []string{"endpoint_policy_key_" + tt.traceMode}, traces[0].SortReasons)
			require.Equal(t, []string{"endpoint_policy_url_" + tt.traceMode}, traces[1].SortReasons)
			require.Len(t, traces[0].Candidates, 1)
			require.Equal(t, mapped, traces[0].Candidates[0].MappedModel)
			require.Contains(t, traces[0].Candidates[0].Scores, CandidateScore{Dimension: "effort", Score: 75})
			serialized, err := json.Marshal(traces)
			require.NoError(t, err)
			require.NotContains(t, string(serialized), apiKey)
		})
	}
}

func TestEndpointPolicyFilteringKeepsUnknownBindingsAndSeparatesRuntimeDecay(t *testing.T) {
	const (
		channel = "ch-decay-budget"
		baseURL = "https://fixture-decay-budget.invalid"
		costly  = "sk-fixture-over-budget"
		decayed = "sk-fixture-opportunistic"
		unknown = "sk-fixture-never-observed"
	)
	store := newTestProfileStore(t)
	decay := NewFastDecayScorer()
	for _, key := range []string{costly, decayed} {
		uid := GenerateEndpointUID(channel, baseURL, KeyHashFromAPIKey(key))
		require.NoError(t, store.Upsert(&KeyEndpointProfile{
			ChannelUID: channel, ChannelKind: "messages", EndpointUID: uid, BaseURL: baseURL,
			KeyHash: KeyHashFromAPIKey(key), HealthState: HealthStateHealthy, AvailableModels: []string{"fixture-model"},
		}))
		if key == decayed {
			for i := 0; i < 16; i++ {
				decay.RecordResult(uid, false)
			}
		}
	}
	deps := EndpointPolicyDeps{
		ProfileStore: store, FastDecay: decay, ChannelMaxGroupMultiplier: floatPtr(1),
		APIKeyConfigs: []config.APIKeyConfig{
			{Key: costly, GroupMultiplier: floatPtr(3)},
			{Key: decayed, ConsumptionPolicy: config.KeyConsumptionOpportunistic},
		},
	}
	req := &RequestProfile{Model: "fixture-model", ChannelKind: "messages"}
	active := BuildEndpointPolicy(deps, req, RoutingModeActive)
	dryRun := BuildEndpointPolicy(deps, req, RoutingModeDryRun)
	keys := []string{costly, decayed, unknown}
	require.Equal(t, []string{unknown}, active.FilterKeyBindings(channel, baseURL, keys))
	require.Equal(t, []string{decayed, unknown}, dryRun.FilterKeyBindings(channel, baseURL, keys))
	require.Empty(t, active.FilterKeyBindings(channel, baseURL, []string{costly, decayed}))
	_, reason := active.ResolvedTargetForBinding(channel, baseURL, unknown)
	require.Equal(t, "no_profile", reason)
	_, reason = active.ResolvedTargetByEndpointUID("unknown-endpoint")
	require.Equal(t, "no_profile", reason)
	withoutProfiles := BuildEndpointPolicy(EndpointPolicyDeps{}, req, RoutingModeActive)
	_, reason = withoutProfiles.ResolvedTargetForBinding(channel, baseURL, unknown)
	require.Equal(t, "resolver_unavailable", reason)
	_, reason = withoutProfiles.ResolvedTargetByEndpointUID("unknown-endpoint")
	require.Equal(t, "resolver_unavailable", reason)
}
