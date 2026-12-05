package autopilot

import (
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestActiveEndpointPolicyKeepsOriginalOrderAfterScoringPanic(t *testing.T) {
	store := newTestProfileStore(t)
	const base, key = "https://fixture.invalid", "sk-fixture-one"
	profile := newTestProfile("fixture-profile", "fixture-channel", "messages", base)
	require.NoError(t, store.Upsert(profile))
	var configurationReads int
	policy := BuildEndpointPolicy(EndpointPolicyDeps{
		ProfileStore: store,
		GetRoutingCfg: func() config.AutopilotRoutingConfig {
			configurationReads++
			panic("fixture configuration snapshot unavailable")
		},
	}, &RequestProfile{Model: "fixture-model", ChannelKind: "messages"}, RoutingModeAuto)
	urls := []string{"https://other.invalid", base}
	sortedURLs, urlCandidates := policy.SortURLs(urls)
	require.Equal(t, urls, sortedURLs)
	require.Equal(t, make([]EndpointCandidate, len(urls)), urlCandidates)
	keys := []string{key, "sk-fixture-two"}
	sortedKeys, keyCandidates := policy.SortKeys(base, keys)
	require.Equal(t, keys, sortedKeys)
	require.Equal(t, make([]EndpointCandidate, len(keys)), keyCandidates)
	require.Equal(t, 2, configurationReads)
}

func TestEndpointPolicyReturnsResolutionStateWithoutScoring(t *testing.T) {
	store := newTestProfileStore(t)
	const base, key, channel = "https://fixture.invalid", "sk-fixture-binding", "fixture-channel"
	hash := KeyHashFromAPIKey(key)
	uid := GenerateEndpointUID(channel, base, hash)
	profile := newTestProfile(uid, channel, "messages", base)
	profile.KeyHash = hash
	require.NoError(t, store.Upsert(profile))
	req := &RequestProfile{Model: "fixture-model", ChannelKind: "messages"}

	withResolver := BuildEndpointPolicy(EndpointPolicyDeps{
		ProfileStore: store, ModelResolver: &ModelResolver{},
		GetRoutingCfg: func() config.AutopilotRoutingConfig { return config.AutopilotRoutingConfig{} },
	}, req, RoutingModeAssist)
	target, reason := withResolver.ResolvedTargetByEndpointUID(uid)
	require.Nil(t, target)
	require.Equal(t, "auto_resolve_disabled", reason)
	target, reason = withResolver.ResolvedTargetForBinding(channel, base, key)
	require.Nil(t, target)
	require.Equal(t, "auto_resolve_disabled", reason)
	target, reason = withResolver.ResolvedTargetForBinding("", base, key)
	require.Nil(t, target)
	require.Equal(t, "no_profile", reason)

	withoutResolver := BuildEndpointPolicy(EndpointPolicyDeps{}, req, RoutingModeAssist)
	target, reason = withoutResolver.ResolvedTargetByEndpointUID(uid)
	require.Nil(t, target)
	require.Equal(t, "resolver_unavailable", reason)
	target, reason = withoutResolver.ResolvedTargetForBinding(channel, base, key)
	require.Nil(t, target)
	require.Equal(t, "resolver_unavailable", reason)
	require.Nil(t, withoutResolver.FilterKeyBindings(channel, base, nil))
}

func TestEndpointPolicyEffortScoreIsInformationalInDecisionTrace(t *testing.T) {
	req := &RequestProfile{Model: "fixture-model", ChannelKind: "messages"}
	for _, test := range []struct {
		effort EffortLevel
		score  float64
	}{
		{EffortOff, 0},
		{EffortMinimal, 15},
		{EffortLow, 30},
		{EffortMedium, 50},
		{EffortHigh, 75},
		{EffortXhigh, 88},
		{EffortMax, 95},
		{EffortUltra, 100},
		{EffortLevel("fixture-unknown"), 50},
	} {
		trace := buildEndpointTrace(req, []EndpointCandidate{{
			ChannelKind: "messages", MappedModel: "fixture-mapped-model", Score: 73,
			MappedEffort: test.effort, MappedEffortDecided: true,
		}}, "key_active", time.Now())
		require.Equal(t, 1, trace.CandidatesAfter)
		require.Equal(t, "fixture-mapped-model", trace.Candidates[0].MappedModel)
		require.EqualValues(t, 73, trace.Candidates[0].TotalScore)
		scores := trace.Candidates[0].Scores
		require.Equal(t, CandidateScore{Dimension: "effort", Score: test.score}, scores[len(scores)-1])
	}
}

func TestEndpointPolicyStableSortPrefersCostThenOriginTier(t *testing.T) {
	items := []string{"regular", "community", "first-1", "first-2", "local"}
	candidates := []EndpointCandidate{
		{Score: 50, CostScore: 55, OriginTier: OriginTierFirst},
		{Score: 50, CostScore: 60, OriginTier: OriginTierThird},
		{Score: 50, CostScore: 60, OriginTier: OriginTierFirst},
		{Score: 50, CostScore: 60, OriginTier: OriginTierFirst},
		{Score: 50, CostScore: 60, OriginTier: OriginTierLocal},
	}
	sortEndpointsByScore(items, candidates)
	require.Equal(t, []string{"first-1", "first-2", "community", "local", "regular"}, items)
}

func TestEndpointPolicyFilterSummaryIncludesDecayAndMissingReason(t *testing.T) {
	decisions := []keyBindingDecision{
		{HardEligible: true, FastDecayEligible: false, ConsumptionPolicy: config.KeyConsumptionOpportunistic},
		{HardEligible: false},
		{HardEligible: true, FastDecayEligible: true},
		{HardEligible: false, Candidate: EndpointCandidate{Reason: "model_ineligible"}},
		{HardEligible: false, Candidate: EndpointCandidate{Reason: "model_ineligible"}},
	}
	require.Equal(t, "opportunistic_decayed=1, unknown=1, model_ineligible=2", summarizeKeyBindingFilterReasons(decisions, true))
	require.Equal(t, "unknown=1, model_ineligible=2", summarizeKeyBindingFilterReasons(decisions, false))
}

func TestEndpointPolicyFiltersDecayedOpportunisticBindingOnlyInActiveMode(t *testing.T) {
	store := newTestProfileStore(t)
	decay := NewFastDecayScorer()
	const channel, base = "fixture-channel", "https://fixture.invalid"
	const opportunistic, normal = "sk-fixture-opportunistic", "sk-fixture-normal"
	for _, key := range []string{opportunistic, normal} {
		hash := KeyHashFromAPIKey(key)
		uid := GenerateEndpointUID(channel, base, hash)
		profile := newTestProfile(uid, channel, "messages", base)
		profile.KeyHash, profile.HealthState = hash, HealthStateHealthy
		profile.AvailableModels = []string{"fixture-model"}
		require.NoError(t, store.Upsert(profile))
		for range 6 {
			decay.RecordStreamBreak(uid)
		}
		require.Less(t, decay.Score(uid), fastDecayFilterThreshold)
	}
	deps := EndpointPolicyDeps{
		ProfileStore: store, FastDecay: decay,
		APIKeyConfigs: []config.APIKeyConfig{
			{Key: opportunistic, ConsumptionPolicy: config.KeyConsumptionOpportunistic},
			{Key: normal, ConsumptionPolicy: config.KeyConsumptionNormal},
		},
	}
	req := &RequestProfile{Model: "fixture-model", ChannelKind: "messages"}
	keys := []string{opportunistic, normal}
	active := BuildEndpointPolicy(deps, req, RoutingModeAuto)
	require.Equal(t, []string{normal}, active.FilterKeyBindings(channel, base, keys))
	dryRun := BuildEndpointPolicy(deps, req, RoutingModeDryRun)
	require.Equal(t, keys, dryRun.FilterKeyBindings(channel, base, keys))
}
