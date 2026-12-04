package scheduler

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/conversation"
)

func TestSelectionDistinguishesMissingChannelsFromPrefixOnlyChannels(t *testing.T) {
	pool := []config.UpstreamConfig{{Name: "dedicated", ChannelUID: "fixture-dedicated", BaseURL: "https://fixture-dedicated.example.invalid",
		APIKeys: []string{"fixture-key"}, Status: "active", RoutePrefix: "dedicated", SupportedModels: []string{"*"},
	}}
	configured, cleanup := createTestScheduler(t, config.Config{
		Upstream: pool, ChatUpstream: pool, GeminiUpstream: pool, ResponsesUpstream: pool,
		ImagesUpstream: pool, VectorsUpstream: pool,
	})
	t.Cleanup(cleanup)
	empty, cleanup := createTestScheduler(t, config.Config{})
	t.Cleanup(cleanup)
	for _, protocol := range []struct {
		kind ChannelKind
		name string
	}{{ChannelKindMessages, "Messages"}, {ChannelKindChat, "Chat"}, {ChannelKindGemini, "Gemini"}, {ChannelKindResponses, "Responses"}, {ChannelKindImages, "Images"}, {ChannelKindVectors, "Vectors"}} {
		t.Run(protocol.name, func(t *testing.T) {
			assertSelectionRouteError(t, empty, protocol.kind, "", "活跃 "+protocol.name, "active_model_filter", "")
			assertSelectionRouteError(t, configured, protocol.kind, "", "默认路由的 "+protocol.name, "default_route_filter", "route_prefix_only")
			assertSelectionRouteError(t, configured, protocol.kind, "missing", "no channels with route prefix", "route_prefix_filter", "route_prefix_mismatch")
			result, err := configured.SelectChannelWithOptions(t.Context(), SelectionOptions{Kind: protocol.kind, RoutePrefix: "dedicated"})
			if err != nil || result == nil || result.Route.Kind != string(protocol.kind) || result.Upstream.RoutePrefix != "dedicated" {
				t.Errorf("dedicated %s route = %+v, error %v", protocol.name, result, err)
			}
		})
	}
}

func assertSelectionRouteError(t *testing.T, scheduler *ChannelScheduler, kind ChannelKind, prefix, message, stage, reason string) {
	t.Helper()
	selection, err := scheduler.SelectChannelWithOptions(t.Context(), SelectionOptions{Kind: kind, RoutePrefix: prefix})
	trace, ok := SelectionTraceFromError(err)
	if selection != nil || err == nil || !strings.Contains(err.Error(), message) || !ok {
		t.Fatalf("selection returned %+v and %v; want an error matching %q with its trace", selection, err, message)
	}
	if !slices.Contains(trace.Stages, SelectionTraceStage{Name: stage, Count: 0}) || trace.Selected != nil || trace.Kind != kind {
		t.Errorf("failed selection trace = %+v; want stage %q with zero candidates", trace, stage)
	}
	if reason != "" {
		assertSelectionCandidateReason(t, trace, stage, reason)
	}
}

func TestSelectionRejectsFailedPinAndRetainsCandidateFilterErrors(t *testing.T) {
	configured, cleanup := createTestScheduler(t, config.Config{Upstream: []config.UpstreamConfig{
		{Name: "fixture", ChannelUID: "fixture", BaseURL: "https://fixture.example.invalid", APIKeys: []string{"fixture-key"}, Status: "active"},
	}})
	t.Cleanup(cleanup)
	upstream := configured.configManager.GetConfig().Upstream[0]
	result, err := configured.SelectChannelWithOptions(t.Context(), SelectionOptions{
		Kind: ChannelKindMessages, ChannelName: upstream.Name, FailedChannels: map[int]bool{0: true},
	})
	if result != nil || err == nil {
		t.Fatalf("failed pin returned %+v, %v", result, err)
	}
	trace, ok := SelectionTraceFromError(err)
	if !ok {
		t.Fatal("failed pin did not report a selection trace")
	}
	assertSelectionCandidateReason(t, trace, "channel_pin", "failed_in_request")

	rejection := errors.New("fixture candidate policy unavailable")
	for _, reason := range []error{rejection, nil} {
		result, err := configured.SelectChannelWithOptions(t.Context(), SelectionOptions{
			Kind: ChannelKindMessages,
			CandidateFilter: func([]ChannelInfo, func(ChannelInfo) *config.UpstreamConfig, func(ChannelInfo, *config.UpstreamConfig) bool) ([]ChannelInfo, error) {
				return nil, reason
			},
		})
		trace, ok := SelectionTraceFromError(err)
		if result != nil || !ok || (reason != nil && !errors.Is(err, reason)) {
			t.Fatalf("candidate rejection returned %+v, %v; want traced error", result, err)
		}
		if reason == nil {
			assertSelectionCandidateReason(t, trace, "candidate_filter", "filtered_out")
		}
	}
}

func TestSelectionFallsBackWhenRequestedOverrideIsCooling(t *testing.T) {
	configured, cleanup := createTestScheduler(t, config.Config{Upstream: []config.UpstreamConfig{
		{Name: "override", ChannelUID: "override-fixture", BaseURL: "https://override.example.invalid", APIKeys: []string{"fixture-first"}, Status: "active"},
		{Name: "fallback", ChannelUID: "fallback-fixture", BaseURL: "https://fallback.example.invalid", APIKeys: []string{"fixture-second"}, Status: "active"},
	}})
	t.Cleanup(cleanup)
	overrides := conversation.NewOverrideManager(time.Hour)
	t.Cleanup(overrides.Stop)
	configured.SetConversationComponents(nil, overrides)
	upstream := configured.configManager.GetConfig().Upstream[0]
	if err := overrides.SetOverride("fixture-conversation", string(ChannelKindMessages), "fixture-user", []conversation.ChannelEntry{
		{ChannelIndex: 0, ChannelName: upstream.Name},
	}, time.Hour); err != nil {
		t.Fatal(err)
	}
	configured.MarkChannelCooldown(ChannelKindMessages, 0, time.Hour)
	result, err := configured.SelectChannelWithOptions(t.Context(), SelectionOptions{Kind: ChannelKindMessages, UserID: "fixture-user"})
	if result == nil || err != nil || result.ChannelIndex != 1 || result.Trace.Selected.Reason != "manual_override" {
		t.Fatalf("cooling override returned %+v, %v; want healthy fallback", result, err)
	}
	assertSelectionCandidateReason(t, result.Trace, "manual_override", "runtime_unavailable")
	if ordered, ok := overrides.GetOverrideForUserWithRole(string(ChannelKindMessages), "fixture-user", ""); !ok || len(ordered) != 1 || ordered[0].ChannelIndex != 0 {
		t.Errorf("routing fallback changed the stored override: %+v", ordered)
	}
	defaultRoute, err := configured.SelectChannelWithOptions(t.Context(), SelectionOptions{Kind: ChannelKindMessages})
	if err != nil || defaultRoute == nil || defaultRoute.Route != result.Route || defaultRoute.Trace.Selected.Reason != "priority_order" {
		t.Fatalf("default route with a cooling channel returned %+v, %v; want the healthy route", defaultRoute, err)
	}
	assertSelectionCandidateReason(t, defaultRoute.Trace, "priority_order", "runtime_cooldown")
}

func assertSelectionCandidateReason(t *testing.T, trace *SelectionTrace, stage, reason string) {
	t.Helper()
	if !slices.ContainsFunc(trace.Candidates, func(candidate SelectionTraceCandidate) bool {
		return candidate.Stage == stage && candidate.Reason == reason
	}) {
		t.Errorf("trace candidates = %+v; want %s/%s", trace.Candidates, stage, reason)
	}
}
