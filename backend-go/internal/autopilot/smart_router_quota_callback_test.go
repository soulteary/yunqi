package autopilot

import (
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/quota"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestSmartRouterPublishesProtocolCandidatesWithQuotaHeadroom(t *testing.T) {
	active := baseTestConfig()
	active.AutopilotRouting = config.DefaultAutopilotRoutingConfig()
	active.Upstream[0].ChannelUID = "fixture-low-quota"
	active.Upstream[1].ChannelUID = "fixture-high-quota"
	active.Upstream[2].ChannelUID = "fixture-unknown-quota"
	cfg, cleanup := createTestConfigManager(t, active)
	t.Cleanup(cleanup)
	router := createTestSmartRouter(t, cfg)
	quotas := quota.NewManager()
	limit, low, high := 100.0, 15.0, 80.0
	quotas.UpdateChannelProviderAPI("fixture-low-quota", "low-account", []quota.Value{{
		Dimension: quota.DimRequests, Limit: &limit, Remaining: &low,
	}}, nil)
	quotas.UpdateChannelConfigured("fixture-high-quota", "high-account", []quota.Value{{
		Dimension: quota.DimRequests, Limit: &limit, Remaining: &high,
	}})
	router.SetQuotaManager(quotas)
	require.Same(t, quotas, router.QuotaManager())

	var ranked []RoutingCandidate
	var rankedModel, rankedKind string
	router.SetOnCandidatesRanked(func(model, kind string, candidates []RoutingCandidate) {
		rankedModel, rankedKind = model, kind
		ranked = append(ranked[:0], candidates...)
	})
	upstreams := cfg.GetConfig().Upstream
	channels := make([]scheduler.ChannelInfo, 0, len(upstreams))
	for i, upstream := range upstreams {
		channels = append(channels, scheduler.ChannelInfo{Index: i, Status: "active", Name: upstream.Name})
	}
	profile := testProfile()
	filter := router.CandidateFilterFor(profile)
	require.NotNil(t, filter)
	available := func(_ scheduler.ChannelInfo, _ *config.UpstreamConfig) bool { return true }
	lookup := func(channel scheduler.ChannelInfo) *config.UpstreamConfig { return &upstreams[channel.Index] }
	result, err := filter(channels, lookup, available)
	require.NoError(t, err)
	require.NotEmpty(t, result)
	require.Equal(t, profile.Model, rankedModel)
	require.Equal(t, "messages", rankedKind)

	observed := make(map[string]float64)
	for _, option := range ranked {
		for _, score := range option.Scores {
			if score.Dimension == "quota_headroom" {
				require.Positive(t, score.Weight)
				observed[option.ChannelUID] = score.Score
			}
		}
	}
	require.Equal(t, map[string]float64{
		"fixture-low-quota": 0.15, "fixture-high-quota": 0.8, "fixture-unknown-quota": 0.5,
	}, observed)

	router.SetQuotaManager(nil)
	require.Nil(t, router.QuotaManager())
	ranked = nil
	_, err = filter(channels, lookup, available)
	require.NoError(t, err)
	require.NotEmpty(t, ranked)
	for _, option := range ranked {
		for _, score := range option.Scores {
			if score.Dimension == "quota_headroom" {
				require.Equal(t, 0.5, score.Score)
			}
		}
	}
}
