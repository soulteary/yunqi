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
	"github.com/soulteary/yunqi/internal/middleware"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/soulteary/yunqi/internal/warmup"
	"github.com/stretchr/testify/require"
)

func TestUpstreamFailoverEmitsEndpointAndProxyObservations(t *testing.T) {
	const firstKey, backupKey = "fixture-primary", "fixture-backup"
	const model, channelUID = "fixture-model", "observed-channel"
	const requestBody = `{"model":"fixture-model","messages":[]}`
	const responseBody = `{"ok":true}`
	const proxyMask = "fixture-proxy-mask"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch request.Header.Get("X-Fixture-Key") {
		case firstKey:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"message":"temporarily unavailable"}}`)
		case backupKey:
			_, _ = io.WriteString(w, responseBody)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(server.Close)
	cfgManager, sch, metricsManager, cleanup := newTestFailoverDependencies(t, config.UpstreamConfig{
		ChannelUID: channelUID, Name: "observed", BaseURL: server.URL, ServiceType: "openai",
		APIKeys: []string{firstKey, backupKey}, Status: "active",
	})
	t.Cleanup(cleanup)
	upstream := cfgManager.GetConfig().Upstream[0]
	w := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(w)
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(requestBody))
	r = r.WithContext(autopilot.ContextWithRequestProfile(r.Context(), autopilot.RequestProfile{TaskDomain: autopilot.TaskDomainCoding}))
	httpbridge.SetRequest(c, r)
	httpbridge.SetValue(c, middleware.ContextKeyProxyKeyMask, proxyMask)

	oldPolicy, oldNotify := endpointPolicyProviderHook, notifyEndpointResultHook
	oldPost, oldUsage := postSuccessfulProxyHook, usagePatternRecorderHook
	t.Cleanup(func() {
		SetEndpointPolicyProviderHook(oldPolicy)
		SetNotifyEndpointResultHook(oldNotify)
		SetPostSuccessfulProxyHook(oldPost)
		SetUsagePatternRecorderHook(oldUsage)
	})
	var policyCalls, postCalls, usageCalls int
	type result struct {
		endpointUID string
		success     bool
	}
	var results []result
	SetEndpointPolicyProviderHook(func(_ fiber.Ctx, gotModel string, candidate *config.UpstreamConfig) *autopilot.EndpointAttemptPolicy {
		policyCalls++
		require.Equal(t, model, gotModel)
		require.Equal(t, channelUID, candidate.ChannelUID)
		return nil
	})
	SetNotifyEndpointResultHook(func(endpointUID string, success bool) {
		results = append(results, result{endpointUID, success})
	})
	SetPostSuccessfulProxyHook(func(kind, gotModel, uid string, status int, _ int64, body []byte) {
		postCalls++
		require.Equal(t, "messages", kind)
		require.Equal(t, model, gotModel)
		require.Equal(t, channelUID, uid)
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, requestBody, string(body))
		require.Equal(t, responseBody, w.Body.String(), "observation ran before the client response was written")
		body[0] = ' '
	})
	SetUsagePatternRecorderHook(func(mask, kind, uid, gotModel string, domain autopilot.TaskDomain) {
		usageCalls++
		require.Equal(t, proxyMask, mask)
		require.Equal(t, "messages", kind)
		require.Equal(t, channelUID, uid)
		require.Equal(t, model, gotModel)
		require.Equal(t, autopilot.TaskDomainCoding, domain)
	})

	body := []byte(requestBody)
	handled, key, _, failoverErr, _, err := TryUpstreamWithAllKeys(
		c, config.NewEnvConfig(), cfgManager, sch, scheduler.ChannelKindMessages, "Messages",
		metricsManager, &upstream, []warmup.URLLatencyResult{{URL: server.URL, OriginalIdx: 0}}, body, nil, false,
		func(next *config.UpstreamConfig, failed map[string]bool) (string, error) {
			return cfgManager.GetNextAPIKey(next, failed, "Messages")
		},
		func(c fiber.Ctx, attempt *config.UpstreamConfig, key string) (*http.Request, error) {
			request, err := http.NewRequestWithContext(httpbridge.Request(c).Context(), http.MethodPost, attempt.BaseURL, strings.NewReader(requestBody))
			if err != nil {
				return nil, err
			}
			request.Header.Set("X-Fixture-Key", key)
			return request, nil
		},
		func(string) {}, nil, nil,
		func(c fiber.Ctx, response *http.Response, _ *config.UpstreamConfig, _ string, _ []byte) (*types.Usage, error) {
			defer response.Body.Close()
			_, err := io.Copy(httpbridge.Writer(c), response.Body)
			return nil, err
		},
		model, "", 0, sch.GetChannelLogStore(scheduler.ChannelKindMessages),
	)
	require.NoError(t, err)
	require.Nil(t, failoverErr)
	require.True(t, handled)
	require.Equal(t, backupKey, key)
	require.Equal(t, requestBody, string(body))
	require.Equal(t, 1, policyCalls)
	require.Equal(t, 1, postCalls)
	require.Equal(t, 1, usageCalls)
	require.Equal(t, []result{
		{autopilot.GenerateEndpointUID(channelUID, server.URL, autopilot.KeyHashFromAPIKey(firstKey)), false},
		{autopilot.GenerateEndpointUID(channelUID, server.URL, autopilot.KeyHashFromAPIKey(backupKey)), true},
	}, results)
}
