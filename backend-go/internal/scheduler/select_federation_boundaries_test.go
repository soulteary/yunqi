package scheduler

import (
	"context"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestFederationUsesReviewedUpstreamModelAndContext(t *testing.T) {
	cfg := federationTestConfig()
	cfg.ChatUpstream[0].ModelImport = &config.ModelImportState{
		Policy:   config.ModelImportPolicy{Enabled: true},
		Approved: []config.ImportedModel{{ID: "fixture-public", UpstreamID: "fixture-upstream"}},
	}
	cfg.ChatUpstream[0].ModelCapabilities = map[string]config.UpstreamModelCapability{
		"fixture-upstream": {ContextWindowTokens: 2000, MaxOutputTokens: 100},
	}
	cfg.ResponsesUpstream[0].RoutePrefix = "responses-only"
	scheduler, cleanup := createTestScheduler(t, cfg)
	t.Cleanup(cleanup)
	scheduler.SetModelSupportResolverProvider(func(_ context.Context, kind ChannelKind, _ *config.UpstreamConfig, model string) (bool, string, string, string) {
		if kind == ChannelKindChat {
			return true, "fixture-unreviewed", "fixture", ""
		}
		return true, model, "fixture", ""
	})
	chatRoute := ChannelRouteRef{Kind: string(ChannelKindChat), Index: 0, ChannelUID: "chat-k3"}

	tests := []struct {
		name        string
		model       string
		requirement *ContextRequirement
		skipReason  string
		skipDetail  string
	}{
		{
			name:  "reviewed mapping and clampable output",
			model: "fixture-public",
			requirement: &ContextRequirement{
				InputTokens: 2000, RequiredTokens: 2250, OutputTokens: 250, ExplicitOutputMax: true,
			},
		},
		{
			name:  "reviewed mapping with window validation delegated",
			model: "fixture-public",
			requirement: &ContextRequirement{
				InputTokens: 2001, RequiredTokens: 2251, SkipWindowValidation: true,
			},
		},
		{
			name:        "reviewed model exceeds capacity",
			model:       "fixture-public",
			requirement: &ContextRequirement{InputTokens: 2001, RequiredTokens: 2251},
			skipReason:  "context_window_exceeded", skipDetail: "fixture-upstream",
		},
		{
			name: "resolved model outside catalog", model: "fixture-alias",
			skipReason: "unsupported_model", skipDetail: "outside approved import catalog",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			trace := newSelectionTrace(SelectionOptions{Kind: ChannelKindMessages, Model: test.model})
			candidates := scheduler.federateDefaultCandidates(context.Background(), ChannelKindMessages, nil, test.model, test.requirement, trace)
			if test.skipReason != "" {
				require.Empty(t, candidates)
				require.Len(t, trace.Candidates, 1)
				require.Equal(t, chatRoute, trace.Candidates[0].Route)
				require.Equal(t, "protocol_federation", trace.Candidates[0].Stage)
				require.Equal(t, test.skipReason, trace.Candidates[0].Reason)
				require.Equal(t, test.skipDetail, trace.Candidates[0].Details)
				return
			}
			require.Len(t, candidates, 1)
			require.Equal(t, chatRoute, candidates[0].Route)
			require.Equal(t, "fixture-upstream", candidates[0].ActualModel)
			require.Equal(t, "converted", candidates[0].ProtocolFidelity)
			require.Empty(t, trace.Candidates)
		})
	}
}

func TestFederationWithoutResolverKeepsNativeCandidateAndChecksSupportedModels(t *testing.T) {
	cfg := federationTestConfig()
	cfg.ChatUpstream[0].SupportedModels = []string{"fixture-model"}
	cfg.ResponsesUpstream[0].SupportedModels = []string{"another-model"}
	scheduler, cleanup := createTestScheduler(t, cfg)
	t.Cleanup(cleanup)
	ctx := context.Background()
	const model = "fixture-model"
	native := ChannelInfo{Route: channelRouteRef(ChannelKindMessages, 0, &cfg.Upstream[0]), Index: 0, Status: "active"}
	trace := newSelectionTrace(SelectionOptions{Kind: ChannelKindMessages, Model: model})

	candidates := scheduler.federateDefaultCandidates(ctx, ChannelKindMessages, []ChannelInfo{native}, model, nil, trace)
	require.Len(t, candidates, 2)
	require.Equal(t, native.Route, candidates[0].Route)
	require.Equal(t, "native", candidates[0].ProtocolFidelity)
	require.Equal(t, "chat-k3", candidates[1].Route.ChannelUID)
	require.Equal(t, model, candidates[1].ActualModel)
	require.Len(t, trace.Candidates, 1)
	require.Equal(t, "responses-sib", trace.Candidates[0].Route.ChannelUID)
	require.Equal(t, "unsupported_model", trace.Candidates[0].Reason)

	require.Equal(t, candidates, scheduler.federateDefaultCandidates(ctx, ChannelKindMessages, candidates, model, nil, nil))
	require.Equal(t, []ChannelInfo{native}, scheduler.federateDefaultCandidates(ctx, ChannelKindChat, []ChannelInfo{native}, model, nil, nil))
	require.Empty(t, scheduler.protocolFederationSiblings("", ChannelKindMessages))
	require.Empty(t, scheduler.protocolFederationSiblings("acct-a", ChannelKindChat))
}
