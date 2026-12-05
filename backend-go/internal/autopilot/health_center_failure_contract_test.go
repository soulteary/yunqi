package autopilot

import (
	"net/http"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestHealthCenterMiniMaxRefreshRejectsUnsupportedOrRotatedCredentials(t *testing.T) {
	store := newTestProfileStore(t)
	const channel, ordinary = "fixture-health-center", "sk-fixture-payg"
	manager := newTestManagerForResolveAPIKey(t, config.Config{
		Upstream: []config.UpstreamConfig{{
			ChannelUID: channel, BaseURL: "https://fixture.invalid", APIKeys: []string{ordinary},
		}},
	})
	manager.store = store
	router := httpbridge.NewApp()
	RegisterRoutes(router, manager)
	for _, test := range []struct{ endpoint, key, error string }{
		{"fixture-not-plan", ordinary, "不是 MiniMax Token Plan"},
		{"fixture-rotated", "sk-cp-fixture-rotated", "无法解析"},
	} {
		profile := newTestProfile(test.endpoint, channel, "messages", "https://fixture.invalid")
		profile.KeyHash = KeyHashFromAPIKey(test.key)
		require.NoError(t, store.Upsert(profile))
		response := performRequest(router, http.MethodPost, "/health-center/endpoints/"+test.endpoint+"/token-plan-usage/refresh?force=true", "")
		require.Equalf(t, http.StatusBadRequest, response.Code, "%s", response.Body)
		require.Contains(t, response.Body.String(), test.error)
		require.NotContains(t, response.Body.String(), test.key)
	}
}

func TestHealthCenterMiniMaxRefreshReturnsServiceErrorForUnavailableStore(t *testing.T) {
	router := httpbridge.NewApp()
	RegisterRoutes(router, &Manager{})
	response := performRequest(router, http.MethodPost, "/health-center/endpoints/fixture/token-plan-usage/refresh?force=true", "")
	require.Equal(t, http.StatusBadGateway, response.Code)
	require.Contains(t, response.Body.String(), "画像存储不可用")
}

func TestHealthCenterBuildsProtocolLabelsForUnnamedChannels(t *testing.T) {
	names := buildChannelNameMap(config.Config{
		Upstream:       []config.UpstreamConfig{{Name: "fixture-invalid"}, {ChannelUID: "ch_fixture-messages"}},
		ChatUpstream:   []config.UpstreamConfig{{ChannelUID: "ch_fixture-chat", Name: "Explicit chat name"}},
		ImagesUpstream: []config.UpstreamConfig{{ChannelUID: "ch_fixture-images"}},
	})
	require.Equal(t, map[string]string{
		"ch_fixture-messages": "messages#fixture-messages",
		"ch_fixture-chat":     "Explicit chat name",
		"ch_fixture-images":   "images#fixture-images",
	}, names)
}
