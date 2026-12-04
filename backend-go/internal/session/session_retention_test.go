package session

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/routingref"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
)

func TestSessionRetentionRemovesExpiredOverLimitAndDanglingMappings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := NewEphemeralSessionManager(time.Minute, 2, 10)
		item := types.ResponsesItem{Type: "message", Role: "user"}
		expired := manager.CreateCompactedSession("expired-response", []types.ResponsesItem{item}, 5)
		current := manager.CreateCompactedSession("current-response", []types.ResponsesItem{item}, 10)
		manager.RecordResponseMapping("dangling-response", "missing-session")
		_, err := manager.GetSessionByResponseID("dangling-response")
		require.Error(t, err)
		time.Sleep(45 * time.Second)
		touched, err := manager.GetOrCreateSession("current-response")
		require.NoError(t, err)
		require.Equal(t, current, touched.ID)

		tooManyMessages := manager.CreateCompactedSession("messages-response", []types.ResponsesItem{item, item, item}, 3)
		tooManyTokens := manager.CreateCompactedSession("tokens-response", []types.ResponsesItem{item}, 11)
		time.Sleep(16 * time.Second)
		manager.cleanup()

		for _, id := range []string{expired, tooManyMessages, tooManyTokens} {
			_, err := manager.GetSession(id)
			require.Error(t, err, "session %s should have been removed", id)
		}
		for _, response := range []string{"expired-response", "messages-response", "tokens-response", "dangling-response"} {
			_, err := manager.GetOrCreateSession(response)
			require.Error(t, err, "response %s should not resolve to a session", response)
		}
		session, err := manager.GetSessionByResponseID("current-response")
		require.NoError(t, err)
		require.Equal(t, current, session.ID)
		require.Equal(t, "current-response", session.LastResponseID)
		require.Equal(t, 10, session.TotalTokens)
		require.Equal(t, 1, manager.GetStats()["total_sessions"])
		require.Equal(t, 1, manager.GetStats()["total_mappings"])
	})
}

func TestTraceAffinityRetentionRefreshesOnlyTheActiveRoute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := NewTraceAffinityManagerWithTTL(2 * time.Minute)
		defer manager.Stop()
		chat := routingref.RouteRef{Kind: "chat", Index: 2, ChannelUID: "chat-fixture"}
		messages := routingref.RouteRef{Kind: "messages", Index: 2, ChannelUID: "messages-fixture"}
		manager.SetPreferredRoute("active-user", chat)
		manager.SetPreferredRoute("quiet-user", messages)
		manager.SetPreferredRoute("", chat)
		manager.UpdateLastUsed("")
		_, ok := manager.GetPreferredRoute("", "chat")
		require.False(t, ok)
		require.Equal(t, 2*time.Minute, manager.GetTTL())
		require.Equal(t, 2, manager.Size())

		time.Sleep(90 * time.Second)
		manager.UpdateLastUsed("active-user")
		time.Sleep(35 * time.Second)
		_, ok = manager.GetPreferredRoute("quiet-user", "messages")
		require.False(t, ok)
		require.Equal(t, 1, manager.Cleanup())
		snapshot := manager.GetAll()
		require.Len(t, snapshot, 1)
		require.Equal(t, chat, snapshot["active-user"].Route)

		manager.RemoveByRoute(messages)
		route, ok := manager.GetPreferredRoute("active-user", "chat")
		require.True(t, ok)
		require.Equal(t, chat, route)
		manager.Remove("active-user")
		index, ok := manager.GetPreferredChannel("active-user")
		require.False(t, ok)
		require.Equal(t, -1, index)
	})
}
