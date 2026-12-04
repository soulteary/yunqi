package scheduler

import (
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestSchedulerCandidatePolicyReceivesRoutesAndRuntimeAvailability(t *testing.T) {
	cfg := config.Config{Upstream: []config.UpstreamConfig{
		{Name: "cooling", ChannelUID: "fixture-cooling", BaseURL: "https://cooling.invalid", APIKeys: []string{"fixture-cooling-key"}, Status: "active", Priority: 1},
		{Name: "suspended", ChannelUID: "fixture-suspended", BaseURL: "https://suspended.invalid", APIKeys: []string{"fixture-suspended-key"}, Status: "suspended", Priority: 2},
		{Name: "ready", ChannelUID: "fixture-ready", BaseURL: "https://ready.invalid", APIKeys: []string{"fixture-ready-key"}, Status: "active", Priority: 3},
	}}
	scheduler, cleanup := createTestScheduler(t, cfg)
	t.Cleanup(cleanup)
	scheduler.MarkChannelCooldown(ChannelKindMessages, 0, time.Hour)
	result, err := scheduler.SelectChannelWithOptions(t.Context(), SelectionOptions{
		Kind: ChannelKindMessages,
		CandidateFilter: func(channels []ChannelInfo, lookup func(ChannelInfo) *config.UpstreamConfig, available func(ChannelInfo, *config.UpstreamConfig) bool) ([]ChannelInfo, error) {
			require.Len(t, channels, 3)
			var selected []ChannelInfo
			for _, channel := range channels {
				upstream := lookup(channel)
				require.NotNil(t, upstream)
				require.Equal(t, channel.Route.ChannelUID, upstream.ChannelUID)
				if available(channel, upstream) {
					selected = append(selected, channel)
				}
			}
			return selected, nil
		},
	})
	require.NoError(t, err)
	require.Equal(t, "fixture-ready", result.Route.ChannelUID)
	require.Equal(t, 1, result.CandidateCount)
	assertSelectionCandidateReason(t, result.Trace, "candidate_filter", "filtered_out")
}

func TestSchedulerKeylessChannelErrorNamesRequestedProtocol(t *testing.T) {
	const endpoint = "https://keyless.invalid"
	keyless := func(name string) []config.UpstreamConfig {
		return []config.UpstreamConfig{{Name: name, BaseURL: endpoint, Status: "active"}}
	}
	scheduler, cleanup := createTestScheduler(t, config.Config{
		Upstream: keyless("m"), ResponsesUpstream: keyless("r"), ChatUpstream: keyless("c"),
		GeminiUpstream: keyless("g"), ImagesUpstream: keyless("i"), VectorsUpstream: keyless("v"),
	})
	t.Cleanup(cleanup)
	for _, test := range []struct {
		kind ChannelKind
		name string
	}{
		{ChannelKindMessages, "Messages"},
		{ChannelKindResponses, "Responses"},
		{ChannelKindChat, "Chat"},
		{ChannelKindGemini, "Gemini"},
		{ChannelKindImages, "Images"},
		{ChannelKindVectors, "Vectors"},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, err := scheduler.SelectChannelWithOptions(t.Context(), SelectionOptions{Kind: test.kind})
			require.Nil(t, result)
			require.ErrorContains(t, err, "API Key 的 "+test.name)
			trace, ok := SelectionTraceFromError(err)
			require.True(t, ok)
			require.Equal(t, test.kind, trace.Kind)
			assertSelectionCandidateReason(t, trace, "key_availability_filter", "no_selectable_keys")
		})
	}
}
