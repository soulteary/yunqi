package common

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestUpstreamRequestPreparationAppliesProviderLimitsBeforeSending(t *testing.T) {
	const channel, key, model = "fixture-normalization", "fixture-key", "fixture-model"
	cache := config.NewChannelCompatCache()
	t.Cleanup(swapChannelCompatCacheForTest(cache))
	require.True(t, cache.Record(channel, autopilot.KeyHashFromAPIKey(key), model, config.TraitUnsupportedBetaHeader, true,
		config.CompatSourceErrorSignal, "unsupported anthropic-beta header: fixture-beta-2026"))
	wireBodies := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		wireBodies <- body
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(server.Close)
	cfg, sch, mm, cleanup := newTestFailoverDependencies(t, config.UpstreamConfig{
		Name: "fixture", ChannelUID: channel, BaseURL: server.URL, Status: "active", ServiceType: "claude",
		APIKeys: []string{key},
		ModelCapabilities: map[string]config.UpstreamModelCapability{
			model: {MaxOutputTokens: 96, ParamConstraints: &config.ModelParamConstraints{FixedParams: []string{"temperature"}}},
		},
	})
	t.Cleanup(cleanup)

	body := []byte(`{
		"model":"fixture-model","temperature":0.2,"max_tokens":200,
		"system":[{"type":"text","text":"Use the fixture context","cache_control":{"type":"ephemeral"}},{"type":"text","text":"Use the fixture context"}],
		"messages":[{"role":"user","content":"Find a book"}]
	}`)
	rec := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(rec)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(body))))
	upstream := cfg.GetConfig().Upstream[0]
	var learnedTokens []string
	handled, usedKey, _, failover, _, err := TryUpstreamWithAllKeys(
		c, &config.EnvConfig{}, cfg, sch, scheduler.ChannelKindMessages, "Messages", mm, &upstream,
		BuildDefaultURLResults([]string{server.URL}), body, nil, false,
		func(upstream *config.UpstreamConfig, excluded map[string]bool) (string, error) {
			return cfg.GetNextAPIKey(upstream, excluded, "Messages")
		},
		func(c fiber.Ctx, up *config.UpstreamConfig, _ string) (*http.Request, error) {
			learnedTokens = up.GetLearnedRejectedBetaTokens()
			wire := GetEffectiveRequestBody(c, body)
			return http.NewRequestWithContext(httpbridge.Request(c).Context(), http.MethodPost, up.BaseURL, strings.NewReader(string(wire)))
		},
		func(string) {}, nil, nil, func(c fiber.Ctx, resp *http.Response, _ *config.UpstreamConfig, _ string, _ []byte) (*types.Usage, error) {
			defer func() { _ = resp.Body.Close() }()
			return nil, PassthroughResponse(c, resp)
		},
		model, "", 0, sch.GetChannelLogStore(scheduler.ChannelKindMessages),
	)
	require.NoError(t, err)
	require.True(t, handled)
	assert.Nil(t, failover)
	assert.Equal(t, key, usedKey)
	assert.Empty(t, upstream.GetLearnedRejectedBetaTokens())
	assert.Equal(t, []string{"fixture-beta-2026"}, learnedTokens)
	select {
	case wire := <-wireBodies:
		data := gjson.ParseBytes(wire)
		assert.EqualValues(t, 96, data.Get("max_tokens").Int())
		assert.False(t, data.Get("temperature").Exists())
		assert.Equal(t, "Find a book", data.Get("messages.0.content").String())
		require.Len(t, data.Get("system").Array(), 1)
		assert.Equal(t, "ephemeral", data.Get("system.0.cache_control.type").String())
	default:
		t.Fatal("fixture did not receive the prepared request")
	}
}
