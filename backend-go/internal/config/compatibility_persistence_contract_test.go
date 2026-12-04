package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCompatibilityPersistenceExpiresEachEvidenceSourceIndependently(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-30 * 24 * time.Hour)
	const channel = "fixture-channel"
	const key = "fixture-key-hash"
	const model = "model-fixture"
	fixture := channelCompatFile{
		Entries: map[string]*ChannelCompatEntry{
			channel + ":" + key + ":" + model: {
				DetectedAt: now, Traits: map[CompatTrait]CompatTraitState{TraitDowngradeDeveloperRole: {Enabled: true}},
				ContextLimit: &ContextLimitState{MaxInputTokens: 12000, LearnedAt: old},
				OutputLimit:  &OutputLimitState{MaxOutputTokens: 4000, LearnedAt: now},
			},
			channel + ":" + key + ":expired-output": {
				DetectedAt: now, OutputLimit: &OutputLimitState{MaxOutputTokens: 3000, LearnedAt: old},
			},
			channel + ":" + key + ":empty-fact": {DetectedAt: now},
			channel + ":" + key + ":old-entry": {
				DetectedAt: old, Traits: map[CompatTrait]CompatTraitState{TraitDowngradeDeveloperRole: {Enabled: true}},
			},
			channel + ":" + key + ":nil": nil,
		},
		ContextWindows: map[string]*ContextWindowLearnedState{
			contextWindowLearnedKey(channel, "messages", model): {
				ProvenInputTokens: 20000, ProvenAt: old, ModelsAPIWindow: 16000, ModelsAPIAt: now,
			},
			contextWindowLearnedKey(channel, "chat", model): {
				ProvenInputTokens: 18000, ProvenAt: now, ModelsAPIWindow: 24000, ModelsAPIAt: old,
			},
			contextWindowLearnedKey(channel, "vectors", model): nil,
			contextWindowLearnedKey(channel, "images", model): {
				ProvenInputTokens: 32000, ProvenAt: old, ModelsAPIWindow: 32000, ModelsAPIAt: old,
			},
		},
		LatencyPenalty: map[string]*LatencyPenaltyState{
			latencyPenaltyKey(channel, key, model, "fixture-task"): {SlowStreak: 3, LastSlowAt: old},
		},
	}
	path := filepath.Join(t.TempDir(), "compatibility.json")
	payload, err := json.Marshal(fixture)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, payload, 0600))

	cache := NewChannelCompatCacheWithPersistence(path)
	require.Equal(t, 1, cache.Size())
	require.True(t, cache.HasAnyTrait(channel, key, model))
	require.False(t, cache.HasAnyTrait(channel, key, "old-entry"))
	_, hasLimit := cache.ContextLimit(channel, key, model)
	require.False(t, hasLimit)
	output, hasOutput := cache.OutputLimit(channel, key, model)
	require.True(t, hasOutput)
	require.Equal(t, 4000, output.MaxOutputTokens)
	windows := cache.ContextWindowLearnedEntries()
	require.Len(t, windows, 2)
	require.Zero(t, windows[contextWindowLearnedKey(channel, "messages", model)].ProvenInputTokens)
	require.Equal(t, 16000, windows[contextWindowLearnedKey(channel, "messages", model)].ModelsAPIWindow)
	require.Equal(t, 18000, windows[contextWindowLearnedKey(channel, "chat", model)].ProvenInputTokens)
	require.Zero(t, windows[contextWindowLearnedKey(channel, "chat", model)].ModelsAPIWindow)

	cache.Clear()
	reopened := NewChannelCompatCacheWithPersistence(path)
	require.Zero(t, reopened.Size())
	require.Empty(t, reopened.ContextWindowLearnedEntries())
}

func TestCompatibilityPersistenceReadsLegacyFlatEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "compatibility.json")
	require.NoError(t, os.WriteFile(path, nil, 0600))
	require.Zero(t, NewChannelCompatCacheWithPersistence(path).Size())

	legacy := map[string]ChannelCompatEntry{
		"legacy-channel:legacy-key:legacy-model": {
			DetectedAt:  time.Now().UTC(),
			OutputLimit: &OutputLimitState{MaxOutputTokens: 3000, LearnedAt: time.Now().UTC()},
		},
	}
	payload, err := json.Marshal(legacy)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, payload, 0600))
	cache := NewChannelCompatCacheWithPersistence(path)
	require.Equal(t, 1, cache.Size())
	limit, ok := cache.OutputLimit("legacy-channel", "legacy-key", "legacy-model")
	require.True(t, ok)
	require.Equal(t, 3000, limit.MaxOutputTokens)
}
