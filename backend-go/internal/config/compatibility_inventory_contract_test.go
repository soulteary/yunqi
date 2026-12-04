package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestVerifiedToolModelInventoryKeepsRuntimeEvidenceAndRouteScope(t *testing.T) {
	cache := NewChannelCompatCache()
	const route = "logical-a#responses"
	for _, tt := range []struct {
		route, digest, model string
		source               string
		enabled              bool
	}{
		{route, "runtime-key-one", "Model-A", CompatSourceRuntimeSignal, true},
		{route, "runtime-key-two", "model-a", CompatSourceRuntimeSignal, true},
		{route, "probe-key", "Model-B", CompatSourceProbe, true},
		{route, "old-key", "expired-model", CompatSourceRuntimeSignal, true},
		{route, "unverified-key", "unverified-model", CompatSourceProbe, false},
		{"logical-a#messages", "other-key", "foreign-model", CompatSourceRuntimeSignal, true},
	} {
		_ = cache.Record(tt.route, tt.digest, tt.model, TraitVerifiedToolCalls, tt.enabled, tt.source, "fixture evidence")
	}
	cache.mu.Lock()
	cache.cache[GenerateCacheKey(route, "old-key", "expired-model")].DetectedAt = time.Now().Add(-channelCompatTTL - time.Hour)
	cache.mu.Unlock()
	if got := cache.VerifiedToolCallModelsForChannel(route, true); !reflect.DeepEqual(got, map[string]bool{"model-a": true}) {
		t.Fatalf("runtime model inventory included unrelated evidence: %v", got)
	}
	all := cache.VerifiedToolCallModelsForChannel(route, false)
	if !reflect.DeepEqual(all, map[string]bool{"model-a": true, "model-b": true}) {
		t.Fatalf("all verified model inventory = %v", all)
	}
	all["model-a"] = false
	if !cache.IsToolCallVerifiedForChannelModel(route, "MODEL-A") || cache.IsToolCallVerifiedForChannelModel("", "MODEL-A") || cache.VerifiedToolCallModelsForChannel("missing", false) != nil {
		t.Fatal("model lookup used caller-owned or unrelated inventory")
	}
}

func TestContextWindowSnapshotShowsFreshnessAndKeepsOtherEvidenceOnClear(t *testing.T) {
	path := filepath.Join(t.TempDir(), "channel-compat.json")
	cache := NewChannelCompatCacheWithPersistence(path)
	now := time.Now()
	stale := now.Add(-contextWindowLearnedTTL - time.Hour)
	for _, sample := range []struct {
		channel, kind, model string
		at                   time.Time
		limit                int
	}{
		{"z-channel", "responses", "model-z", now, 300_000},
		{"a-channel", "responses", "model-a", now, 200_000},
		{"a-channel", "messages", "model-b", now, 150_000},
		{"a-channel", "messages", "model-a", stale, 100_000},
	} {
		if !cache.RecordContextWindowProven(sample.channel, sample.kind, sample.model, sample.limit, sample.at) {
			t.Fatalf("could not record window for %s/%s/%s", sample.channel, sample.kind, sample.model)
		}
	}
	cache.RecordModelsAPIContextWindow("a-channel", "messages", "model-a", 180_000, now)
	_ = cache.Record("a-channel", "key", "model-a", TraitDowngradeDeveloperRole, true, CompatSourceRuntimeSignal, "fixture runtime")
	assertContextWindowInventory(t, cache.ContextWindowSnapshot())
	if cleared := cache.ClearContextWindows(); cleared != 4 || len(cache.ContextWindowSnapshot()) != 0 || cache.ClearContextWindows() != 0 {
		t.Fatalf("window reset reported %d and retained stale data", cleared)
	}
	reopened := NewChannelCompatCacheWithPersistence(path)
	if _, ok := reopened.Trait("a-channel", "key", "model-a", TraitDowngradeDeveloperRole); !ok || len(reopened.ContextWindowSnapshot()) != 0 {
		t.Fatal("clearing learned windows changed other compatibility evidence or revived a discarded window")
	}
}

func assertContextWindowInventory(t *testing.T, entries []ContextWindowSnapshotEntry) {
	t.Helper()
	keys := make([]string, 0, len(entries))
	for _, entry := range entries {
		keys = append(keys, entry.ChannelUID+"/"+entry.Kind+"/"+entry.Model)
	}
	want := []string{"a-channel/messages/model-a", "a-channel/messages/model-b", "a-channel/responses/model-a", "z-channel/responses/model-z"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("context window keys = %v, want %v", keys, want)
	}
	stale := entries[0]
	if stale.ProvenFresh || !stale.ModelsAPIFresh || stale.ProvenInputTokens != 100_000 || stale.ModelsAPIWindow != 180_000 {
		t.Fatalf("snapshot lost the distinction between stale and fresh evidence: %+v", stale)
	}
}

func TestCompatibilityClearTraitPersistsOnlyTheRequestedRemoval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "channel-compat.json")
	cache := NewChannelCompatCacheWithPersistence(path)
	const route = "logical-a#responses"
	_ = cache.Record(route, "one", "model", TraitDowngradeDeveloperRole, true, CompatSourceRuntimeSignal, "fixture runtime")
	_ = cache.Record(route, "one", "model", TraitVerifiedToolCalls, true, CompatSourceProbe, "fixture probe")
	_ = cache.Record(route, "two", "model", TraitDowngradeDeveloperRole, true, CompatSourceRuntimeSignal, "fixture runtime")
	cache.RecordContextWindowProven("logical-a", "responses", "model", 100_000, time.Now())
	if count := cache.ClearTrait(TraitDowngradeDeveloperRole); count != 2 || cache.Size() != 1 {
		t.Fatalf("trait clear removed the wrong cache entries, cleared=%d remaining=%d", count, cache.Size())
	}
	reopened := NewChannelCompatCacheWithPersistence(path)
	if !reopened.IsToolCallVerifiedForChannelModel(route, "model") || len(reopened.ContextWindowSnapshot()) != 1 {
		t.Fatal("trait clear discarded other compatibility evidence")
	}
	if count := reopened.ClearTrait(""); count != 1 {
		t.Fatalf("complete trait reset reported %d remaining cache entries", count)
	}
	reopened = NewChannelCompatCacheWithPersistence(path)
	if reopened.Size() != 0 || len(reopened.ContextWindowSnapshot()) != 0 {
		t.Fatal("complete reset revived discarded compatibility evidence")
	}
}

func TestCompatibilityCacheIgnoresCorruptDiskStateAndCanLearnAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "channel-compat.json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	cache := NewChannelCompatCacheWithPersistence(path)
	if cache.Size() != 0 || len(cache.ContextWindowSnapshot()) != 0 {
		t.Fatal("malformed persistence initialized nonempty compatibility state")
	}
	_ = cache.Record("route", "key", "model", TraitDowngradeDeveloperRole, true, CompatSourceRuntimeSignal, "fixture runtime")
	if err := cache.Flush(); err != nil {
		t.Fatalf("fresh compatibility evidence could not replace corrupt state: %v", err)
	}
	reopened := NewChannelCompatCacheWithPersistence(path)
	if _, ok := reopened.Trait("route", "key", "model", TraitDowngradeDeveloperRole); !ok {
		t.Fatal("fresh evidence was not available after reloading")
	}
}
