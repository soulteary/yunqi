package autopilot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestHealthCenterOverviewAndChannelsAggregateActiveEndpointEvidence(t *testing.T) {
	store := newTestProfileStore(t)
	const uid = "dashboard-primary"
	first := newTestProfile("healthy", uid, "chat", "https://first.example.test")
	first.HealthState, first.SuccessRate15m = HealthStateHealthy, 0.9
	first.SpeedTier, first.ConnectSampleCount, first.P95ConnectLatencyMs = SpeedTierSlow, connectLatencyMinSamples, 1500
	first.FirstByteSampleCount, first.P95FirstByteLatencyMs = 8, 100
	second := newTestProfile("limited", uid, "chat", "https://second.example.test")
	second.HealthState, second.SuccessRate15m = HealthStateLimited, 0.5
	second.SpeedTier, second.ConnectSampleCount, second.P95ConnectLatencyMs = SpeedTierSlow, 1, 9000
	second.FirstByteSampleCount, second.P95FirstByteLatencyMs = 4, 300
	third := newTestProfile("dead", "dashboard-other", "responses", "https://other.example.test")
	third.HealthState = HealthStateDead
	for _, profile := range []*KeyEndpointProfile{first, second, third} {
		require.NoError(t, store.Upsert(profile))
	}
	manager := newTestManagerForResolveAPIKey(t, config.Config{
		ChatUpstream: []config.UpstreamConfig{{
			ChannelUID: uid, Name: "Dashboard channel", BaseURL: first.BaseURL, APIKeys: []string{"fixture-key"},
		}},
	})
	manager.store = store
	router := httpbridge.NewApp()
	RegisterRoutes(router, manager)
	handler := httpbridge.Handler(router)

	overview := httptest.NewRecorder()
	handler.ServeHTTP(overview, httptest.NewRequest(http.MethodGet, "/health-center/overview", nil))
	require.Equal(t, http.StatusOK, overview.Code)
	var overviewPayload OverviewResponse
	require.NoError(t, json.Unmarshal(overview.Body.Bytes(), &overviewPayload))
	require.Equal(t, 2, overviewPayload.TotalChannels)
	require.Equal(t, 3, overviewPayload.TotalEndpoints)
	require.Equal(t, 1, overviewPayload.StateCounts[string(HealthStateHealthy)])
	require.Equal(t, 1, overviewPayload.StateCounts[string(HealthStateLimited)])
	require.Equal(t, 1, overviewPayload.StateCounts[string(HealthStateDead)])

	channels := httptest.NewRecorder()
	handler.ServeHTTP(channels, httptest.NewRequest(http.MethodGet, "/health-center/channels", nil))
	require.Equal(t, http.StatusOK, channels.Code)
	var payload ChannelsResponse
	require.NoError(t, json.Unmarshal(channels.Body.Bytes(), &payload))
	require.Len(t, payload.Channels, 2)
	items := make(map[string]ChannelHealthItem, len(payload.Channels))
	for _, channel := range payload.Channels {
		items[channel.ChannelUID] = channel
	}
	channel := items[uid]
	require.Equal(t, "Dashboard channel", channel.ChannelName)
	require.Equal(t, "chat", channel.ChannelKind)
	require.Equal(t, 2, channel.EndpointCount)
	require.Equal(t, 1, channel.HealthyCount)
	require.Equal(t, 1, channel.LimitedCount)
	require.InDelta(t, 0.7, channel.AvgSuccessRate, 0.0001)
	require.Equal(t, string(SpeedTierSlow), channel.SpeedTier)
	require.EqualValues(t, 1500, channel.P95ConnectLatencyMs)
	require.EqualValues(t, 12, channel.FirstByteSampleCount)
	require.EqualValues(t, 300, channel.P95FirstByteLatencyMs)
	require.Equal(t, 1, items["dashboard-other"].DeadCount)
}

func TestHealthCenterEndpointDetailAndRefreshUseCachedMaskedMetadata(t *testing.T) {
	store := newTestProfileStore(t)
	const uid, key = "fixture-minimax", "sk-cp-fixture-private"
	now := time.Now().UTC().Truncate(time.Second)
	profile := newTestProfile("fixture-endpoint", uid, "messages", "https://api.minimax.io")
	profile.KeyHash = ""
	profile.MetricsKey = KeyHashFromAPIKey(key)
	profile.KeyMask = "sk-cp***ate"
	profile.HealthEvidence = []string{"configured", "recent probe"}
	profile.LastSuccessAt, profile.GroupChangedAt, profile.UpdatedAt = &now, &now, now
	profile.MiniMaxTokenPlanUsage = &MiniMaxTokenPlanUsage{
		FetchedAt: now, Models: []MiniMaxTokenPlanModelUsage{{ModelName: "fixture-plan-model"}},
	}
	require.NoError(t, store.Upsert(profile))
	manager := newTestManagerForResolveAPIKey(t, config.Config{
		Upstream: []config.UpstreamConfig{{ChannelUID: uid, BaseURL: profile.BaseURL, APIKeys: []string{key}}},
	})
	manager.store = store
	router := httpbridge.NewApp()
	RegisterRoutes(router, manager)
	handler := httpbridge.Handler(router)

	details := httptest.NewRecorder()
	handler.ServeHTTP(details, httptest.NewRequest(http.MethodGet, "/health-center/channels/"+uid+"/endpoints", nil))
	require.Equal(t, http.StatusOK, details.Code)
	require.NotContains(t, details.Body.String(), key)
	var payload EndpointsResponse
	require.NoError(t, json.Unmarshal(details.Body.Bytes(), &payload))
	require.Len(t, payload.Endpoints, 1)
	endpoint := payload.Endpoints[0]
	require.Equal(t, profile.MetricsKey, endpoint.KeyHash)
	require.Equal(t, profile.KeyMask, endpoint.KeyMask)
	require.Equal(t, "configured; recent probe", endpoint.HealthEvidence)
	require.Equal(t, now.Format(time.RFC3339), endpoint.LastSuccessAt)
	require.Equal(t, now.Format(time.RFC3339), endpoint.GroupChangedAt)
	require.NotEmpty(t, endpoint.UpdatedAt)
	require.True(t, endpoint.TokenPlanUsageSupported)

	cached := httptest.NewRecorder()
	handler.ServeHTTP(cached, httptest.NewRequest(http.MethodPost, "/health-center/endpoints/fixture-endpoint/token-plan-usage/refresh", nil))
	require.Equal(t, http.StatusOK, cached.Code)
	require.Contains(t, cached.Body.String(), `"cached":true`)
	require.Contains(t, cached.Body.String(), "fixture-plan-model")
	missing := httptest.NewRecorder()
	handler.ServeHTTP(missing, httptest.NewRequest(http.MethodPost, "/health-center/endpoints/unknown/token-plan-usage/refresh", nil))
	require.Equal(t, http.StatusNotFound, missing.Code)
}
