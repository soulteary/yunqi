package handlers

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/conversation"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestConversationManagementFiltersWithoutPurgingOtherKinds(t *testing.T) {
	manager := newCapabilityManagementFixture(t, []config.UpstreamConfig{{Name: "fixture-route", BaseURL: "http://127.0.0.1:1/fixture", ServiceType: "claude", APIKeys: []string{"fixture-channel-key"}}})
	tracker := conversation.NewConversationTracker(time.Hour, 24*time.Hour, "")
	t.Cleanup(tracker.Stop)
	overrides := conversation.NewOverrideManager(30 * time.Minute)
	t.Cleanup(overrides.Stop)
	messages := metrics.NewMetricsManager()
	t.Cleanup(messages.Stop)
	sch := scheduler.NewChannelScheduler(manager, messages, nil, nil, nil, nil, nil, nil)
	t.Cleanup(sch.GetVectorsMetricsManager().Stop)
	tracker.Track("messages", "fixture-messages-user", "fixture-model", 0, "fixture-channel", "session-messages", "fixture turn", 1, "main")
	tracker.Track("chat", "fixture-chat-user", "fixture-model", 0, "fixture-channel", "session-chat", "fixture turn", 1, "main")
	seq := []conversation.ChannelEntry{{ChannelIndex: 0, ChannelName: "fixture-channel"}}
	require.NoError(t, overrides.SetOverride("session-chat", "chat", "fixture-chat-user", seq, -1))
	require.NoError(t, overrides.SetOverride("orphan", "messages", "fixture-old", seq, -1))
	deps := &ConversationHandlerDeps{Tracker: tracker, OverrideManager: overrides, ChannelScheduler: sch, ConfigManager: manager}
	app := httpbridge.NewApp()
	app.Get("/conversations", GetConversations(deps))
	app.Post("/conversations/:id/override", SetConversationOverride(deps))
	app.Delete("/conversations/:id/override", RemoveConversationOverride(deps))
	handler := httpbridge.Handler(app)

	load := func(query string) map[string]json.RawMessage {
		t.Helper()
		response := executeCapabilityManagementRequest(handler, http.MethodGet, "/conversations"+query, "")
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var snapshot map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &snapshot))
		return snapshot
	}
	filtered := load("?kind=messages")
	require.JSONEq(t, "1", string(filtered["total"]))
	require.Contains(t, string(filtered["conversations"]), "session-messages")
	require.NotContains(t, string(filtered["conversations"]), "session-chat")
	require.Contains(t, string(filtered["overrides"]), "session-chat")
	_, exists := overrides.GetOverride("orphan")
	require.True(t, exists)
	full := load("")
	require.JSONEq(t, "2", string(full["total"]))
	require.NotContains(t, string(full["overrides"]), "orphan")
	require.Contains(t, string(full["overrides"]), "session-chat")
	require.Contains(t, string(full["channelsByKind"]), `"messages"`)
	require.NotContains(t, string(full["channelsByKind"]), "fixture-channel-key")

	const path = "/conversations/session-messages/override"
	update := executeCapabilityManagementRequest(handler, http.MethodPost, path, `{"sequence":[{"channelIndex":0,"channelName":"fixture-channel"}],"duration":120}`)
	require.Equal(t, http.StatusOK, update.Code, update.Body.String())
	stored, exists := overrides.GetOverride("session-messages")
	require.True(t, exists)
	require.False(t, stored.IsPerpetual)
	require.Equal(t, 2*time.Minute, stored.ExpiresAt.Sub(stored.SetAt))
	deleted := executeCapabilityManagementRequest(handler, http.MethodDelete, path, "")
	require.Equal(t, http.StatusOK, deleted.Code, deleted.Body.String())
	missing := executeCapabilityManagementRequest(handler, http.MethodDelete, path, "")
	require.Equal(t, http.StatusNotFound, missing.Code, missing.Body.String())
}

func TestConversationOverrideRejectsInvalidEmptyAndMissingRequests(t *testing.T) {
	tracker := conversation.NewConversationTracker(time.Hour, 24*time.Hour, "")
	t.Cleanup(tracker.Stop)
	overrides := conversation.NewOverrideManager(30 * time.Minute)
	t.Cleanup(overrides.Stop)
	tracker.Track("chat", "fixture-user", "fixture-model", 0, "fixture-channel", "fixture-chat-session", "fixture turn", 1, "main")
	deps := &ConversationHandlerDeps{Tracker: tracker, OverrideManager: overrides}
	app := httpbridge.NewApp()
	app.Post("/conversations/:id/override", SetConversationOverride(deps))
	app.Delete("/conversations/:id/override", RemoveConversationOverride(deps))
	handler := httpbridge.Handler(app)
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, "/conversations/override", `{}`, http.StatusNotFound},
		{http.MethodDelete, "/conversations/override", "", http.StatusNotFound},
		{http.MethodPost, "/conversations/fixture-chat-session/override", `{`, http.StatusBadRequest},
		{http.MethodPost, "/conversations/fixture-chat-session/override", `{}`, http.StatusBadRequest},
		{http.MethodPost, "/conversations/no-conversation/override", `{"sequence":[{"channelIndex":0}]}`, http.StatusNotFound},
	} {
		response := executeCapabilityManagementRequest(handler, tc.method, tc.path, tc.body)
		require.Equal(t, tc.status, response.Code, response.Body.String())
	}
	require.Empty(t, overrides.GetAllOverrides())
}
