package scheduler

import (
	"slices"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/conversation"
	"github.com/soulteary/yunqi/internal/warmup"
)

func TestSchedulerTracksConversationStateByProtocolAndConversationID(t *testing.T) {
	tracker := conversation.NewConversationTracker(time.Hour, 2*time.Hour)
	t.Cleanup(tracker.Stop)
	router := &ChannelScheduler{}
	if router.UpdateConversationStatusByID("missing", "completed") || router.UpdateConversationRecap(ChannelKindMessages, "user", "recap") {
		t.Fatal("scheduler without a conversation tracker reported an update")
	}
	router.SetConversationComponents(tracker, nil)
	const user = "fixture-user"
	router.TrackConversationWithStatus(ChannelKindMessages, user, "fixture-sonnet", 1, "messages", "messages-session", "first", 1, "main", "streaming", nil)
	router.TrackConversationWithMessages(ChannelKindChat, user, "fixture-chat", 2, "chat", "chat-session", "second", []string{"first", "second"}, 2, "main", nil)
	message, found := tracker.GetConversationByUser("messages", user)
	if !found || message.Status != "streaming" || message.CurrentChannel != 1 || message.LastUserMessage != "first" {
		t.Fatalf("Messages conversation = %+v, found=%t", message, found)
	}
	if !router.UpdateConversationStatusByID(message.ID, "completed") || !router.UpdateConversationRecap(ChannelKindMessages, user, "fixture recap") {
		t.Fatal("Messages conversation status or recap update was lost")
	}
	router.UpdateConversationStatus(ChannelKindChat, user, "idle")
	assertSchedulerConversationStates(t, tracker, user)
}

func assertSchedulerConversationStates(t *testing.T, tracker *conversation.ConversationTracker, user string) {
	t.Helper()
	message, ok := tracker.GetConversationByUser("messages", user)
	if !ok || message.Status != "completed" || message.LastRecap != "fixture recap" || message.ChannelName != "messages" {
		t.Errorf("updated Messages conversation = %+v", message)
	}
	chat, ok := tracker.GetConversationByUser("chat", user)
	if !ok || chat.Status != "idle" || chat.LastRecap != "" || !slices.Equal(chat.LastUserMessages, []string{"first", "second"}) || chat.ChannelName != "chat" {
		t.Errorf("updated Chat conversation = %+v", chat)
	}
}

func TestSchedulerURLHealthStaysIsolatedByPhysicalProtocol(t *testing.T) {
	router := &ChannelScheduler{urlManager: warmup.NewURLManager(time.Hour, 1)}
	urls := []string{"https://first.example.invalid", "https://second.example.invalid"}
	routes := []ChannelRouteRef{
		{Kind: string(ChannelKindMessages), Index: 7}, {Kind: string(ChannelKindResponses), Index: 7},
		{Kind: string(ChannelKindGemini), Index: 7}, {Kind: string(ChannelKindChat), Index: 7},
		{Kind: string(ChannelKindImages), Index: 7}, {Kind: string(ChannelKindVectors), Index: 7},
	}
	for _, route := range routes {
		assertSchedulerEndpointOrder(t, router, route, urls, urls[0])
	}
	if stats := router.GetURLManagerStats(); stats["total_channels"] != len(routes) {
		t.Fatalf("URL manager has %v states; want %d isolated routes", stats["total_channels"], len(routes))
	}

	vectors := routes[len(routes)-1]
	router.MarkURLFailureForRoute(vectors, urls[0])
	router.MarkURLSuccessForRoute(vectors, urls[1])
	assertSchedulerEndpointOrder(t, router, vectors, urls, urls[1])
	for _, route := range routes[:len(routes)-1] {
		assertSchedulerEndpointOrder(t, router, route, urls, urls[0])
	}
	router.InvalidateURLCache(ChannelKindVectors, vectors.Index)
	assertSchedulerEndpointOrder(t, router, vectors, urls, urls[0])
}

func assertSchedulerEndpointOrder(t *testing.T, router *ChannelScheduler, route ChannelRouteRef, urls []string, first string) {
	t.Helper()
	ordered := router.GetSortedURLsForRoute(route, urls)
	if len(ordered) != len(urls) || ordered[0].URL != first || ordered[0].OriginalIdx != slices.Index(urls, first) || !ordered[0].Success {
		t.Errorf("%s sorted endpoints = %+v, want %s first", route.Kind, ordered, first)
	}
}

func TestSchedulerAffinitySweepUsesTheLiveRouteFromContextBuckets(t *testing.T) {
	router, cleanup := createTestScheduler(t, config.Config{Upstream: []config.UpstreamConfig{
		{Name: "fixture", ChannelUID: "fixture-live-channel", BaseURL: "https://fixture.example.invalid", APIKeys: []string{"fixture-key"}, Status: "active"},
	}})
	t.Cleanup(cleanup)
	const user = "fixture-user"
	router.SetTraceAffinityRouteForRequirement(user, ChannelRouteRef{Kind: "messages", Index: 7, ChannelUID: "removed"}, ChannelKindMessages, nil)
	router.SetTraceAffinityForRequirement(user, 0, ChannelKindMessages, &ContextRequirement{InputTokens: 180000})
	active := router.configManager.GetConfig().Upstream[0]
	if got := router.PreferredChannelNameForUserSweep(user, ChannelKindMessages); got != active.Name {
		t.Errorf("affinity sweep = %q; want %q from live route", got, active.Name)
	}
	if got := router.PreferredChannelNameForUserSweep(user, ChannelKindChat); got != "" {
		t.Errorf("Messages affinity leaked into Chat: %q", got)
	}
	if got := router.PreferredChannelNameForUserSweep("", ChannelKindMessages); got != "" {
		t.Errorf("empty user unexpectedly resolved to %q", got)
	}
}
