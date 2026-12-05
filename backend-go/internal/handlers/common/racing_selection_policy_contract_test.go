package common

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/racing"
	"github.com/soulteary/yunqi/internal/ratelimit"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestRacingChannelLookupKeepsExecutionKindsSeparate(t *testing.T) {
	cfg := config.Config{
		Upstream:          []config.UpstreamConfig{{ChannelUID: "messages-fixture"}},
		ResponsesUpstream: []config.UpstreamConfig{{ChannelUID: "responses-fixture"}},
		GeminiUpstream:    []config.UpstreamConfig{{ChannelUID: "gemini-fixture"}},
		ChatUpstream:      []config.UpstreamConfig{{ChannelUID: "chat-fixture"}},
	}
	for _, kind := range []scheduler.ChannelKind{scheduler.ChannelKindMessages, scheduler.ChannelKindResponses, scheduler.ChannelKindGemini, scheduler.ChannelKindChat} {
		uid := string(kind) + "-fixture"
		channel, index := findRacingChannelByUID(&cfg, uid, kind)
		require.NotNil(t, channel)
		require.Equal(t, uid, channel.ChannelUID)
		require.Zero(t, index)
		channel, _ = findRacingChannelByUID(&cfg, "unrelated-fixture", kind)
		require.Nil(t, channel)
	}
}

func TestRacingShadowSelectionUsesPrimaryEffortAndRejectsUnsupportedCandidates(t *testing.T) {
	const uid, model, key = "fixture-shadow", "fixture-model", "fixture-key"
	manager, sch, _, cleanup := newTestFailoverDependencies(t, config.UpstreamConfig{
		Name: "fixture", ChannelUID: uid, Status: "active", ServiceType: "claude", BaseURL: "https://shadow.example.test", APIKeys: []string{key},
	})
	t.Cleanup(cleanup)
	runs := &racingRuns{in: &RacingAttemptInput{
		CfgManager: manager, Scheduler: sch, Kind: scheduler.ChannelKindMessages, Model: model,
		Selection: &scheduler.SelectionResult{CandidateCount: 3, ExecutionEffort: "xhigh"},
	}}
	candidate := autopilot.RoutingCandidate{ChannelUID: uid, ActualModel: model, KeyIdentity: "fixture-key-id"}
	selection := runs.buildSelectionFromCandidate(candidate, 2)
	require.NotNil(t, selection)
	require.Equal(t, "xhigh", selection.ExecutionEffort)
	require.Equal(t, model, selection.ExecutionModel)
	require.Equal(t, candidate.KeyIdentity, selection.ExecutionKeyIdentity)
	require.Equal(t, uid, selection.Route.ChannelUID)
	require.Equal(t, 3, selection.CandidateCount)
	require.Nil(t, runs.buildSelectionFromCandidate(autopilot.RoutingCandidate{ChannelUID: "missing"}, 2))

	runs.behavior = racing.Behavior{CheapCandidateOnly: true}
	require.Nil(t, runs.buildSelectionFromCandidate(candidate, 1), "candidate costs more than half the primary")
	runs.behavior = racing.Behavior{}
	limits := ratelimit.NewManager()
	t.Cleanup(limits.Stop)
	sch.SetRateLimitManager(limits)
	limits.GetOrCreate("Messages", 0, ratelimit.Config{MaxConcurrent: 1}).SetCooldown(time.Now().Add(time.Minute))
	require.Nil(t, runs.buildSelectionFromCandidate(candidate, 2), "cooled endpoint should not receive a shadow request")
}

func TestRacingCostPreferenceUsesExplicitHeaderOverScenario(t *testing.T) {
	manager, _, _, cleanup := newTestFailoverDependencies(t, config.UpstreamConfig{
		Name: "fixture", ChannelUID: "fixture-cost", Status: "active", BaseURL: "https://cost.example.test", APIKeys: []string{"fixture-key"},
	})
	t.Cleanup(cleanup)
	for _, tc := range []struct{ header, scenario, want string }{
		{" quality_first ", "background", "quality_first"},
		{"invalid", "background", "cost_first"},
		{"", "hard_problem", "quality_first"},
		{"", "auto", "balanced"},
	} {
		ctx, _ := httpbridge.TestContext(httptest.NewRecorder())
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		req.Header.Set("X-Cost-Preference", tc.header)
		req.Header.Set("X-Routing-Scenario", tc.scenario)
		httpbridge.SetRequest(ctx, req)
		require.Equal(t, tc.want, resolveRequestCostPreference(ctx, manager))
	}
}
