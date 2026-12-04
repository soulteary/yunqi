package conversation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/types"
)

func TestConversationTrackerRetentionExpiresSessionsAndPendingTitles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tracker := NewConversationTracker(30*time.Second, 3*time.Minute)
		defer tracker.Stop()
		tracker.UpdateTitle("messages", "pending", "previous request title")
		tracker.Track("messages", "old", "model", 1, "primary", "shared-session", "", 1, "main")
		synctest.Wait()
		time.Sleep(time.Minute + time.Second)
		synctest.Wait()
		idle, ok := tracker.GetConversationByUser("messages", "old")
		if !ok || idle.Status != "idle" {
			t.Fatalf("expected idle conversation after first sweep: %+v", idle)
		}

		time.Sleep(3 * time.Minute)
		synctest.Wait()
		if _, ok := tracker.GetConversationByUser("messages", "old"); ok {
			t.Fatal("expired user still has a conversation mapping")
		}
		if _, ok := tracker.GetConversation("shared-session"); ok {
			t.Fatal("expired session is still listed")
		}

		tracker.Track("messages", "pending", "model", 1, "primary", "shared-session", "fresh prompt", 1, "main")
		fresh, ok := tracker.GetConversationByUser("messages", "pending")
		if !ok || fresh.ID != "shared-session" || fresh.RequestCount != 1 || strings.Contains(fresh.Title, "previous request title") {
			t.Fatalf("expired session or title leaked into replacement: %+v", fresh)
		}
	})
}

func TestConversationTrackerRetentionPrunesOldestAndUnlinksRelationships(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tracker := NewConversationTracker(2*time.Hour, 4*time.Hour)
		defer tracker.Stop()
		tracker.maxConversations = 2
		tracker.Track("chat", "thread-parent", "model", 0, "primary", "thread-parent", "", 1, "main")
		time.Sleep(time.Second)
		tracker.Track("chat", "child", "model", 1, "secondary", "thread-child", "", 1, "subagent", &types.AgentContext{
			AgentRole: "subagent", ParentThreadID: "thread-parent",
		})
		child, ok := tracker.GetConversation("thread-child")
		if !ok || child.ParentConversationID != "thread-parent" {
			t.Fatalf("child was not linked before pruning: %+v", child)
		}
		time.Sleep(time.Second)
		tracker.Track("chat", "latest", "model", 0, "primary", "thread-latest", "", 1, "main")
		time.Sleep(time.Minute)
		synctest.Wait()

		if _, ok := tracker.GetConversation("thread-parent"); ok {
			t.Fatal("oldest conversation was not pruned")
		}
		child, childExists := tracker.GetConversation("thread-child")
		latest, latestExists := tracker.GetConversation("thread-latest")
		if !childExists || child.ParentConversationID != "" || !latestExists {
			t.Fatalf("pruning retained incorrect relationships or sessions: child=%+v latest=%+v", child, latest)
		}
	})
}

func TestConversationTrackerRetentionRetriesPersistenceWithLatestRequestID(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "conversations")
	if err := os.WriteFile(dir, []byte("initially blocks directory creation"), 0600); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(dir, "state.json")
	tracker := NewConversationTracker(time.Hour, 2*time.Hour, filename)
	t.Cleanup(tracker.Stop)
	tracker.SetLastRequestID("chat", "", "ignored")
	tracker.SetLastRequestID("chat", "untracked", "ignored")
	tracker.Track("chat", "user", "model", 0, "primary", "request-session", "", 1, "main")
	tracker.SetLastRequestID("chat", "user", "previous-request")
	tracker.flushToDisk()
	if _, err := os.Stat(filename); err == nil {
		t.Fatal("persistence unexpectedly succeeded under a file")
	}
	tracker.SetLastRequestID("chat", "user", "latest-request")
	tracker.flushToDisk()
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	tracker.flushToDisk()

	restored := NewConversationTracker(time.Hour, 2*time.Hour, filename)
	t.Cleanup(restored.Stop)
	conversation, ok := restored.GetConversationByUser("chat", "user")
	if !ok || conversation.ID != "request-session" || conversation.LastRequestID != "latest-request" || conversation.RequestCount != 1 {
		t.Fatalf("restored conversation after retry = %+v", conversation)
	}
}

func TestConversationTrackerRetentionDropsOnlyExpiredOrOrphanedOverrides(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := NewOverrideManager(30 * time.Second)
		defer manager.Stop()
		sequence := []ChannelEntry{{ChannelIndex: 1, ChannelName: "secondary"}}
		for _, fixture := range []struct {
			id       string
			duration time.Duration
		}{
			{"expired", 0},
			{"orphaned", -1},
			{"active", -1},
		} {
			if err := manager.SetOverride(fixture.id, "chat", fixture.id, sequence, fixture.duration); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		time.Sleep(45 * time.Second)
		if _, ok := manager.GetAllOverrides()["expired"]; ok {
			t.Fatal("snapshot contains an expired override before the cleanup sweep")
		}
		time.Sleep(16 * time.Second)
		synctest.Wait()
		if manager.RemoveOverride("expired") {
			t.Fatal("cleanup did not remove the expired override")
		}

		manager.PurgeOrphans(map[string]bool{"active": true})
		if manager.RemoveOverrideByUser("chat", "orphaned") {
			t.Fatal("orphaned override is still indexed by user")
		}
		active, ok := manager.GetOverrideForUser("chat", "active")
		if !ok || len(active) != 1 || active[0] != sequence[0] {
			t.Fatalf("active override changed during pruning: %v", active)
		}
	})
}
