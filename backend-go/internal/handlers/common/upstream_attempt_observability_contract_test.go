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
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/middleware"
	"github.com/soulteary/yunqi/internal/racing"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpstreamAttemptCorrelatesRequestLogAndEndpointTrace(t *testing.T) {
	const (
		apiKey      = "fixture-key"
		channelUID  = "fixture-channel"
		correlation = "fixture-correlation"
		traceUID    = "fixture-trace"
		model       = "fixture-model"
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(server.Close)
	cfg, sch, mm, cleanup := newTestFailoverDependencies(t, config.UpstreamConfig{
		Name: "fixture", ChannelUID: channelUID, Status: "active", ServiceType: "openai", BaseURL: server.URL, APIKeys: []string{apiKey},
	})
	t.Cleanup(cleanup)
	upstream := cfg.GetConfig().Upstream[0]
	logStore := sch.GetChannelLogStore(scheduler.ChannelKindMessages)
	var attempts []autopilot.EndpointAttemptSummary
	previous := attemptRecorderHook
	t.Cleanup(func() { SetAttemptRecorderHook(previous) })
	SetAttemptRecorderHook(func(uid string, attempt autopilot.EndpointAttemptSummary) {
		assert.Equal(t, traceUID, uid)
		attempts = append(attempts, attempt)
	})

	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	body := `{"model":"fixture-model","thinking":{"type":"enabled","effort":"low"},"messages":[]}`
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)))
	httpbridge.SetValue(c, racing.ContextKeyRole, racing.RolePrimary)
	httpbridge.SetValue(c, middleware.ContextKeyProxyKeyMask, "fixture***mask")
	httpbridge.SetValue(c, "ccx.request_correlation_id", correlation)
	httpbridge.SetValue(c, "ccx.autopilot_trace_uid", traceUID)

	policy := &autopilot.EndpointAttemptPolicy{
		SortKeyBindings: func(_, _ string, keys []string) ([]string, []autopilot.EndpointCandidate) {
			return keys, []autopilot.EndpointCandidate{{ConsumptionPolicy: "subscription", ConfiguredCostMultiplier: 1.5}}
		},
		ResolvedTargetForBinding: func(_, _, _ string) (*autopilot.ResolvedRouteTarget, string) {
			return &autopilot.ResolvedRouteTarget{Model: model, Effort: autopilot.EffortHigh, EffortDecided: true}, ""
		},
	}
	handled, key, _, failover, _, err := TryUpstreamWithAllKeys(
		c, &config.EnvConfig{}, cfg, sch, scheduler.ChannelKindMessages, "Messages", mm, &upstream,
		BuildDefaultURLResults([]string{server.URL}), []byte(body), nil, false,
		func(upstream *config.UpstreamConfig, failed map[string]bool) (string, error) {
			return cfg.GetNextAPIKey(upstream, failed, "Messages")
		},
		func(c fiber.Ctx, upstream *config.UpstreamConfig, _ string) (*http.Request, error) {
			return http.NewRequestWithContext(httpbridge.Request(c).Context(), http.MethodPost, upstream.BaseURL, strings.NewReader(body))
		},
		nil, nil, nil,
		func(c fiber.Ctx, resp *http.Response, _ *config.UpstreamConfig, _ string, _ []byte) (*types.Usage, error) {
			defer func() { _ = resp.Body.Close() }()
			return nil, PassthroughResponse(c, resp)
		},
		model, "", 0, logStore, WithEndpointAttemptPolicy(policy),
	)
	require.NoError(t, err)
	require.True(t, handled)
	assert.Equal(t, apiKey, key)
	assert.Nil(t, failover)

	service := scheduler.NormalizedMetricsServiceType(scheduler.ChannelKindMessages, upstream.ServiceType)
	logs := logStore.Get(metrics.GenerateMetricsIdentityKey(server.URL, apiKey, service))
	require.Len(t, logs, 1)
	log := logs[0]
	assert.Equal(t, racing.RolePrimary, log.RacingRole)
	assert.Equal(t, correlation, log.RequestCorrelationID)
	assert.Equal(t, traceUID, log.AutopilotTraceUID)
	assert.Equal(t, "fixture***mask", log.ProxyKeyMask)
	assert.Equal(t, "autopilot", log.EffortDecisionSource)
	assert.True(t, log.EffortClampedByClient)

	require.Len(t, attempts, 2)
	assert.Equal(t, "started", attempts[0].Status)
	assert.Equal(t, "completed", attempts[1].Status)
	assert.Equal(t, "success", attempts[1].Result)
	for _, attempt := range attempts {
		assert.Equal(t, log.RequestID, attempt.AttemptUID)
		assert.Equal(t, channelUID, attempt.ChannelUID)
		assert.Equal(t, "subscription", attempt.ConsumptionPolicy)
		assert.Equal(t, 1.5, attempt.ConfiguredCostMultiplier)
	}
}
