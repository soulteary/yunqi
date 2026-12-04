package scheduler

import (
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/conversation"
	"github.com/soulteary/yunqi/internal/keypool"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/stretchr/testify/require"
)

func TestManualOverrideFallbackKeepsFailureAndStateReasons(t *testing.T) {
	const user = "fixture-user"
	cfg := config.Config{Upstream: []config.UpstreamConfig{
		{Name: "failed", ChannelUID: "fixture-failed", BaseURL: "https://failed.invalid", APIKeys: []string{"failed-key"}, Status: "active", Priority: 1},
		{Name: "suspended", ChannelUID: "fixture-suspended", BaseURL: "https://suspended.invalid", APIKeys: []string{"suspended-key"}, Status: "suspended", Priority: 2},
	}}
	scheduler, cleanup := createTestScheduler(t, cfg)
	t.Cleanup(cleanup)
	overrides := conversation.NewOverrideManager(time.Hour)
	t.Cleanup(overrides.Stop)
	scheduler.SetConversationComponents(nil, overrides)
	sequence := []conversation.ChannelEntry{
		{ChannelIndex: 0, ChannelName: "failed"},
		{ChannelIndex: 1, ChannelName: "suspended"},
	}
	require.NoError(t, overrides.SetOverride("fixture-conversation", string(ChannelKindMessages), user, sequence, time.Hour))
	result, err := scheduler.SelectChannelWithOptions(t.Context(), SelectionOptions{
		Kind: ChannelKindMessages, UserID: user, FailedChannels: map[int]bool{0: true},
	})
	require.Error(t, err)
	require.Nil(t, result)
	trace, ok := SelectionTraceFromError(err)
	require.True(t, ok)
	assertSelectionCandidateReason(t, trace, "manual_override", "failed_in_request")
	assertSelectionCandidateReason(t, trace, "manual_override", "inactive_status")
	stored, ok := overrides.GetOverrideForUser(string(ChannelKindMessages), user)
	require.True(t, ok)
	require.Equal(t, sequence, stored)
}

func TestSubagentAffinityIgnoresMainRouteAndSkipsOpenModelCircuit(t *testing.T) {
	const user, model = "fixture-user", "fixture-model"
	cfg := config.Config{Upstream: []config.UpstreamConfig{
		{Name: "main", ChannelUID: "fixture-main", BaseURL: "https://main.invalid", APIKeys: []string{"main-key"}, Status: "active", Priority: 1},
		{Name: "subagent", ChannelUID: "fixture-subagent", BaseURL: "https://subagent.invalid", APIKeys: []string{"subagent-key"}, Status: "active", Priority: 1},
	}}
	scheduler, cleanup := createTestScheduler(t, cfg)
	t.Cleanup(cleanup)
	scheduler.SetTraceAffinity(user, 0, ChannelKindMessages)
	scheduler.SetTraceAffinity(user+":subagent", 1, ChannelKindMessages)
	opts := SelectionOptions{Kind: ChannelKindMessages, UserID: user, AgentRole: "subagent", Model: model}
	selected, err := scheduler.SelectChannelWithOptions(t.Context(), opts)
	require.NoError(t, err)
	require.Equal(t, "fixture-subagent", selected.Route.ChannelUID)
	require.Equal(t, "trace_affinity", selected.Reason)

	tracker := scheduler.messagesMetricsManager.ModelCircuit()
	for _, upstream := range cfg.Upstream {
		key := metrics.ModelCircuitKeyHash(upstream.APIKeys[0])
		tracker.RecordModelFailure(upstream.ChannelUID, key, model, "HTTP 403")
		opened, _ := tracker.RecordModelFailure(upstream.ChannelUID, key, model, "HTTP 403")
		require.True(t, opened)
	}
	selected, err = scheduler.SelectChannelWithOptions(t.Context(), opts)
	require.NoError(t, err)
	require.Equal(t, "fixture-main", selected.Route.ChannelUID)
	require.Equal(t, "priority_order", selected.Reason)
	assertSelectionCandidateReason(t, selected.Trace, "trace_affinity", "model_circuit_open")
}

func TestSelectChannelTraceReportsScopeCooldownAndHealthyFallback(t *testing.T) {
	keyConfig := config.APIKeyConfig{Key: "fixture-first", QuotaGroup: "primary-quota"}
	cfg := config.Config{Upstream: []config.UpstreamConfig{
		{Name: "primary", ChannelUID: "fixture-primary", BaseURL: "https://primary.invalid", APIKeys: []string{keyConfig.Key}, APIKeyConfigs: []config.APIKeyConfig{keyConfig}, Status: "active", Priority: 1},
		{Name: "backup", ChannelUID: "fixture-backup", BaseURL: "https://backup.invalid", APIKeys: []string{"fixture-backup"}, Status: "active", Priority: 2},
	}}
	scheduler, cleanup := createTestScheduler(t, cfg)
	t.Cleanup(cleanup)
	scope := keypool.LimiterScopeFor(keyConfig.Key, keyConfig)
	scheduler.MarkLimiterScopeCooldown(ChannelKindMessages, 0, scope, time.Hour)
	result, err := scheduler.SelectChannelWithOptions(t.Context(), SelectionOptions{Kind: ChannelKindMessages})
	require.NoError(t, err)
	require.Equal(t, "fixture-backup", result.Route.ChannelUID)
	require.Equal(t, "priority_order", result.Trace.Selected.Reason)
	require.Len(t, result.Trace.Candidates, 1)
	candidate := result.Trace.Candidates[0]
	require.Equal(t, "fixture-primary", candidate.Route.ChannelUID)
	require.Equal(t, "priority_order", candidate.Stage)
	require.Equal(t, "rate_limit_cooldown", candidate.Reason)
	require.Contains(t, candidate.Details, "scope="+scope)
}
