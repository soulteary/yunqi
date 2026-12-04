package scheduler

import (
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestSelectionRetainsClampableOutputWhenItIsTheOnlyCandidate(t *testing.T) {
	const model = "fixture-model"
	cfg := config.Config{Upstream: []config.UpstreamConfig{{
		Name: "available", ChannelUID: "fixture-available", BaseURL: "https://available.invalid", APIKeys: []string{"fixture-key"},
		ModelCapabilities: map[string]config.UpstreamModelCapability{model: {ContextWindowTokens: 1000, MaxOutputTokens: 100}},
	}}}
	scheduler, cleanup := createTestScheduler(t, cfg)
	t.Cleanup(cleanup)
	opts := SelectionOptions{Kind: ChannelKindMessages, Model: model}
	for _, requirement := range []*ContextRequirement{
		{},
		{OutputTokens: 110, ExplicitOutputMax: true},
		{InputTokens: 1000, OutputTokens: 110, RequiredTokens: 1110, ExplicitOutputMax: true},
	} {
		opts.ContextRequirement = requirement
		result, err := scheduler.SelectChannelWithOptions(t.Context(), opts)
		require.NoError(t, err)
		require.Equal(t, "fixture-available", result.Route.ChannelUID)
		require.Equal(t, 1, result.CandidateCount)
	}
}

func TestValidateUpstreamContextFollowsPerRouteUnknownWindowPolicy(t *testing.T) {
	const model = "fixture-unknown-model"
	const safe = 5000
	cfg := config.Config{ContextRouting: config.ContextRoutingConfig{UnknownSafeWindowTokens: safe}}
	scheduler, cleanup := createTestScheduler(t, cfg)
	t.Cleanup(cleanup)
	restricted := &config.UpstreamConfig{Name: "restricted"}
	allowed := &config.UpstreamConfig{Name: "allowed", AllowUnknownContext: true}
	require.NoError(t, scheduler.ValidateUpstreamContext(ChannelKindResponses, model, restricted, &ContextRequirement{InputTokens: safe}))
	overflow := &ContextRequirement{InputTokens: safe + 1, RequiredTokens: safe + 200}
	err := scheduler.ValidateUpstreamContext(ChannelKindResponses, model, restricted, overflow)
	require.ErrorContains(t, err, "restricted")
	require.ErrorContains(t, err, model)
	require.ErrorContains(t, err, "5001")
	require.ErrorContains(t, err, "5000")
	require.NoError(t, scheduler.ValidateUpstreamContext(ChannelKindResponses, model, allowed, overflow))
	require.NoError(t, scheduler.ValidateUpstreamContext(ChannelKindResponses, model, restricted, &ContextRequirement{OutputTokens: 100, ExplicitOutputMax: true}))

	disabled := false
	cfg.ContextRouting.Enabled = &disabled
	disabledScheduler, cleanupDisabled := createTestScheduler(t, cfg)
	t.Cleanup(cleanupDisabled)
	require.NoError(t, disabledScheduler.ValidateUpstreamContext(ChannelKindResponses, model, restricted, overflow))
}

func TestSelectionAffinitySeparatesLargeContextBuckets(t *testing.T) {
	const user, model = "fixture-user", "fixture-model"
	const kind = ChannelKindMessages
	cfg := config.Config{Upstream: []config.UpstreamConfig{
		{Name: "regular", ChannelUID: "fixture-regular", BaseURL: "https://regular.invalid", APIKeys: []string{"regular-key"}, AllowUnknownContext: true, Status: "active", Priority: 1},
		{Name: "long-context", ChannelUID: "fixture-long", BaseURL: "https://long.invalid", APIKeys: []string{"long-key"}, AllowUnknownContext: true, Status: "active", Priority: 1},
	}}
	scheduler, cleanup := createTestScheduler(t, cfg)
	t.Cleanup(cleanup)
	fourHundredK := &ContextRequirement{InputTokens: 400000}
	overOneMillion := &ContextRequirement{InputTokens: 1000001}
	scheduler.SetTraceAffinityForRequirement(user, 0, kind, fourHundredK)
	scheduler.SetTraceAffinityForRequirement(user, 1, kind, overOneMillion)
	for _, test := range []struct {
		tokens int
		uid    string
		reason string
	}{
		{400000, "fixture-regular", "trace_affinity"},
		{400001, "fixture-regular", "priority_order"},
		{1000000, "fixture-regular", "priority_order"},
		{1000001, "fixture-long", "trace_affinity"},
	} {
		result, err := scheduler.SelectChannelWithOptions(t.Context(), SelectionOptions{
			Kind: kind, UserID: user, Model: model, ContextRequirement: &ContextRequirement{InputTokens: test.tokens},
		})
		require.NoError(t, err)
		require.Equal(t, test.uid, result.Route.ChannelUID, "input tokens %d", test.tokens)
		require.Equal(t, test.reason, result.Reason, "input tokens %d", test.tokens)
	}
}
