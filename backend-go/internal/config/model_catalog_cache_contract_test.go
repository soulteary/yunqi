package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestModelImportDiscoverySeparatesObservedAndDeclaredEndpoints(t *testing.T) {
	policy := ModelImportPolicy{Enabled: true, StripPrefix: "fixture/", Case: "upper"}
	models, err := BuildModelImport(policy, []ModelImportCandidate{
		{ID: "fixture/a", Endpoints: []ModelEndpointMetadata{
			{Type: " anthropic ", Source: "provider_declared", Verified: true},
			{Type: "openai_response", Source: "operator", Verified: true},
			{Type: "google", Source: "probe", Verified: true},
			{Type: "image", Source: "probe"},
			{Type: "embedding", Source: "probe", Verified: true},
			{Type: "unknown", Source: "probe", Verified: true},
		}},
		{ID: "fixture/a", Endpoints: []ModelEndpointMetadata{
			{Type: "messages", Source: "probe", Verified: true},
			{Type: "claude", Source: "provider_declared", Verified: true},
		}},
	}, "discovery")
	require.NoError(t, err)
	require.Equal(t, []ImportedModel{{ID: "A", UpstreamID: "fixture/a", Endpoints: []ModelEndpointMetadata{
		{Type: "gemini", Source: "probe", Verified: true},
		{Type: "images", Source: "probe"},
		{Type: "messages", Source: "probe", Verified: true},
		{Type: "messages", Source: "provider_declared"},
		{Type: "responses", Source: "configured"},
		{Type: "vectors", Source: "probe", Verified: true},
	}}}, models)
}

func TestModelImportRejectsInvalidRulesSourcesAndInventoryBounds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy ModelImportPolicy
	}{
		{"unknown case", ModelImportPolicy{Case: "title"}},
		{"long literal prefix", ModelImportPolicy{StripPrefix: strings.Repeat("f", 257)}},
		{"large filter set", ModelImportPolicy{Exclude: make([]string, 33)}},
		{"empty exclude pattern", ModelImportPolicy{Exclude: []string{""}}},
		{"long replacement", ModelImportPolicy{Rules: []ModelImportRule{{Pattern: "a", Replacement: strings.Repeat("b", 257)}}}},
		{"invalid replacement expression", ModelImportPolicy{Rules: []ModelImportRule{{Pattern: "[", Replacement: "b"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			models, err := BuildModelImport(tc.policy, []ModelImportCandidate{{ID: "fixture"}}, "operator")
			require.ErrorIs(t, err, ErrInvalidModelImport)
			require.Nil(t, models)
		})
	}
	policy := ModelImportPolicy{Enabled: true}
	models, err := BuildModelImport(policy, []ModelImportCandidate{{ID: "fixture"}}, "untrusted")
	require.ErrorIs(t, err, ErrInvalidModelImport)
	require.Nil(t, models)
	models, err = BuildModelImport(policy, make([]ModelImportCandidate, 8193), "discovery")
	require.ErrorContains(t, err, "inventory exceeds import limit")
	require.Nil(t, models)
	candidates := make([]ModelImportCandidate, MaxImportedModels+1)
	for i := range candidates {
		candidates[i].ID = fmt.Sprintf("fixture-%04d", i)
	}
	models, err = BuildModelImport(policy, candidates, "discovery")
	require.ErrorContains(t, err, "filtered model inventory exceeds import limit")
	require.Nil(t, models)
}

func TestLearnedCompatibilityDebouncePersistsLatencyBurstAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "learned-compatibility.json")
		cache := NewChannelCompatCacheWithPersistence(path)
		const channel, key, model, task = "fixture-channel", "fixture-key", "fixture-model", "chat"
		require.False(t, cache.RecordFastEvidence(channel, key, model, task, time.Now()))
		for i := 1; i <= LatencySlowStreakThreshold(); i++ {
			require.Equal(t, i == LatencySlowStreakThreshold(), cache.RecordSlowEvidence(channel, key, model, task, 1600, time.Now()))
		}
		require.True(t, cache.IsLatencyDegraded(channel, model, task))
		_, err := os.Stat(path)
		require.ErrorIs(t, err, os.ErrNotExist)
		time.Sleep(channelCompatFlushDebounce)
		synctest.Wait()
		reopened := NewChannelCompatCacheWithPersistence(path)
		require.True(t, reopened.IsLatencyDegraded(channel, model, task))
		require.False(t, reopened.IsLatencyDegraded(channel, model, "different-task"))
		require.True(t, cache.RecordFastEvidence(channel, key, model, task, time.Now()))
		time.Sleep(channelCompatFlushDebounce)
		synctest.Wait()
		recovered := NewChannelCompatCacheWithPersistence(path)
		require.False(t, recovered.IsLatencyDegraded(channel, model, task))
	})
}

func TestLearnedCompatibilityLegacySnapshotSkipsEmptyAndExpiredEntries(t *testing.T) {
	const channel, key, model = "fixture-channel", "fixture-key", "fixture-model"
	legacy := make(map[string]*ChannelCompatEntry)
	legacy[GenerateCacheKey(channel, key, "null")] = nil
	legacy[GenerateCacheKey(channel, key, "empty")] = &ChannelCompatEntry{DetectedAt: time.Now()}
	legacy[GenerateCacheKey(channel, key, "expired")] = &ChannelCompatEntry{
		DetectedAt: time.Now().Add(-2 * channelCompatTTL),
		Traits:     map[CompatTrait]CompatTraitState{TraitStripEmptyTextBlocks: {Enabled: true}},
	}
	legacy[GenerateCacheKey(channel, key, model)] = &ChannelCompatEntry{
		DetectedAt: time.Now(),
		Traits:     map[CompatTrait]CompatTraitState{TraitStripEmptyTextBlocks: {Enabled: true}},
	}
	data, err := json.Marshal(legacy)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "legacy.json")
	require.NoError(t, os.WriteFile(path, data, 0600))
	cache := NewChannelCompatCacheWithPersistence(path)
	require.Equal(t, 1, cache.Size())
	cache.MarkApplied(channel, key, "missing", TraitStripEmptyTextBlocks)
	cache.MarkApplied(channel, key, model, TraitUnsupportedBetaHeader)
	cache.MarkApplied(channel, key, model, TraitStripEmptyTextBlocks)
	trait, ok := cache.Trait(channel, key, model, TraitStripEmptyTextBlocks)
	require.True(t, ok)
	require.EqualValues(t, 1, trait.ApplyCount)
	require.Equal(t, 1, cache.ClearTrait(TraitStripEmptyTextBlocks))
	require.Zero(t, NewChannelCompatCacheWithPersistence(path).Size())
}
