package common

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/conversation"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStreamingConversationRecordsUserTurnsAndPhysicalChannel(t *testing.T) {
	tracker := conversation.NewConversationTracker(time.Minute, time.Hour)
	t.Cleanup(tracker.Stop)
	router := &scheduler.ChannelScheduler{}
	router.SetConversationComponents(tracker, nil)
	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	agent := &types.AgentContext{AgentRole: "subagent", ParentThreadID: "fixture-parent"}
	SetRequestLogContextWithAgent(c, "fixture-session", 2, agent)
	assert.Empty(t, trackStreamingConversation(c, router, scheduler.ChannelKindMessages, "fixture-model", 3, "fixture-channel"))

	httpbridge.SetValue(c, "lastUserMessage", "second turn")
	httpbridge.SetValue(c, "lastUserMessages", []string{"first turn", "second turn"})
	httpbridge.SetValue(c, "userMessageCount", 2)
	user := trackStreamingConversation(c, router, scheduler.ChannelKindMessages, "fixture-model", 3, "fixture-channel")
	require.Equal(t, "fixture-session", user)
	entry, ok := tracker.GetConversationByUser("messages", user)
	require.True(t, ok)
	assert.Equal(t, "streaming", entry.Status)
	assert.Equal(t, 3, entry.CurrentChannel)
	assert.Equal(t, "fixture-channel", entry.ChannelName)
	assert.Equal(t, "fixture-model", entry.LastModel)
	assert.Equal(t, "second turn", entry.LastUserMessage)
	assert.Equal(t, []string{"first turn", "second turn"}, entry.LastUserMessages)
	assert.Equal(t, "fixture-parent", entry.ParentThreadID)

	snapshot := AgentContextFromFiber(c)
	require.NotNil(t, snapshot)
	snapshot.ParentThreadID = "mutated snapshot"
	assert.Equal(t, "fixture-parent", AgentContextFromFiber(c).ParentThreadID)
}

func TestStreamingConversationRequiresSessionContext(t *testing.T) {
	tracker := conversation.NewConversationTracker(time.Minute, time.Hour)
	t.Cleanup(tracker.Stop)
	router := &scheduler.ChannelScheduler{}
	router.SetConversationComponents(tracker, nil)
	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	httpbridge.SetValue(c, "lastUserMessage", "fixture")
	httpbridge.SetValue(c, "userMessageCount", 1)

	assert.Empty(t, trackStreamingConversation(nil, router, scheduler.ChannelKindMessages, "fixture", 1, "fixture"))
	assert.Empty(t, trackStreamingConversation(c, nil, scheduler.ChannelKindMessages, "fixture", 1, "fixture"))
	assert.Empty(t, trackStreamingConversation(c, router, scheduler.ChannelKindMessages, "fixture", 1, "fixture"))
	SetRequestLogContext(c, "  ", 1)
	assert.Empty(t, trackStreamingConversation(c, router, scheduler.ChannelKindMessages, "fixture", 1, "fixture"))
}
