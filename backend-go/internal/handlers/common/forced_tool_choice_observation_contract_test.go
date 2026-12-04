package common

import (
	"net/http/httptest"
	"testing"

	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestForcedToolChoiceMissRequiresAnUnfulfilledMandatoryTool(t *testing.T) {
	cache := config.NewChannelCompatCache()
	t.Cleanup(config.SwapSharedChannelCompatCacheForTest(cache))
	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	channel := &config.UpstreamConfig{ChannelUID: "fixture-physical", LogicalChannelUID: "fixture-logical", Name: "fixture"}
	const key, model = "fixture-key", "fixture-model"
	hash := autopilot.KeyHashFromAPIKey(key)
	forced := []byte(`{"tools":[{"name":"fixture_clock"}],"tool_choice":{"type":"tool","name":"fixture_clock"}}`)
	optional := []byte(`{"tools":[{"name":"fixture_clock"}],"tool_choice":{"type":"auto"}}`)

	MaybeLearnForcedToolChoiceMiss(c, channel, key, model, forced, true, "messages")
	MaybeLearnForcedToolChoiceMiss(c, channel, key, model, optional, false, "messages")
	MaybeLearnForcedToolChoiceMiss(nil, channel, key, model, forced, false, "messages")
	MaybeLearnForcedToolChoiceMiss(c, &config.UpstreamConfig{}, key, model, forced, false, "messages")
	_, ok := cache.Trait("fixture-logical#messages", hash, model, config.TraitNoToolCallSupport)
	assert.False(t, ok)

	MaybeLearnForcedToolChoiceMiss(c, channel, key, model, forced, false, "messages")
	entry, ok := cache.Trait("fixture-logical#messages", hash, model, config.TraitNoToolCallSupport)
	require.True(t, ok)
	assert.True(t, entry.Enabled)
	assert.Equal(t, config.CompatSourceRuntimeSignal, entry.Source)
	_, ok = cache.Trait("fixture-physical#messages", hash, model, config.TraitNoToolCallSupport)
	assert.False(t, ok)
	_, ok = cache.Trait("fixture-logical#responses", hash, model, config.TraitNoToolCallSupport)
	assert.False(t, ok)
	_, ok = cache.Trait("fixture-logical#messages", autopilot.KeyHashFromAPIKey("fixture-other-key"), model, config.TraitNoToolCallSupport)
	assert.False(t, ok)
}
