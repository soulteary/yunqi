package common

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/racing"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLatencyEvidenceLearnsByTaskAndRecoversFromFastSample(t *testing.T) {
	cache := config.NewChannelCompatCache()
	t.Cleanup(swapChannelCompatCacheForTest(cache))
	previousHub := getRacingHub()
	SetRacingHub(&RacingHub{Registry: racing.NewRegistry()})
	t.Cleanup(func() { SetRacingHub(previousHub) })

	const channel, key, model = "fixture-channel", "fixture-key", "fixture-model"
	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	req := httpbridge.Request(c)
	profile := autopilot.RequestProfile{TaskClass: autopilot.TaskClassWorker}
	httpbridge.SetRequest(c, req.WithContext(autopilot.ContextWithRequestProfile(req.Context(), profile)))
	store := metrics.NewChannelLogStore()

	MaybeLearnLatencyDegradation(c, channel, key, model, false)
	assert.Empty(t, cache.LatencyPenaltySnapshot())

	start := time.Unix(100, 0)
	first := time.Duration(racing.BehaviorForCostPreference("balanced").StreamFloorMs) * time.Millisecond
	StartStreamTimeoutObservation(c, store, "fixture", "request", start)
	observer := GetStreamTimeoutObserver(c)
	require.NotNil(t, observer)
	observer.MarkFirstContent(start.Add(first + time.Millisecond))

	MaybeLearnLatencyDegradation(c, channel, key, model, true)
	assert.Empty(t, cache.LatencyPenaltySnapshot())
	for i := 0; i < config.LatencySlowStreakThreshold(); i++ {
		MaybeLearnLatencyDegradation(c, channel, key, model, false)
	}
	assert.True(t, cache.IsLatencyDegraded(channel, model, string(autopilot.TaskClassWorker)))
	assert.False(t, cache.IsLatencyDegraded(channel, model, string(autopilot.TaskClassSupervisor)))
	entries := cache.LatencyPenaltySnapshot()
	require.Len(t, entries, 1)
	assert.Equal(t, autopilot.KeyHashFromAPIKey(key), entries[0].KeyHash)
	assert.Equal(t, first.Milliseconds()+1, entries[0].LastFirstByteMs)

	RecordLatencyFastEvidenceFromSuccess(c, channel, key, model)
	assert.True(t, cache.IsLatencyDegraded(channel, model, string(profile.TaskClass)))
	StartStreamTimeoutObservation(c, store, "fixture", "request", start)
	GetStreamTimeoutObserver(c).MarkFirstContent(start.Add(first / 4))
	MaybeLearnLatencyDegradation(c, channel, key, model, false)
	assert.False(t, cache.IsLatencyDegraded(channel, model, string(profile.TaskClass)))
}

func TestLatencyRacingTriggerUsesOnlyPinnedCredentialAndModel(t *testing.T) {
	cache := config.NewChannelCompatCache()
	t.Cleanup(swapChannelCompatCacheForTest(cache))
	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	channel := &config.UpstreamConfig{ChannelUID: "fixture-channel", APIKeys: []string{"fixture-first", "fixture-pinned"}}
	selection := &scheduler.SelectionResult{Upstream: channel, ExecutionKeyIdentity: "rotated"}
	recordPrimaryRacingTriggerEvidence(c, nil, "default-model")
	recordPrimaryRacingTriggerEvidence(c, selection, "default-model")
	assert.Empty(t, cache.LatencyPenaltySnapshot())

	selection.ExecutionKeyIdentity = "kh_" + autopilot.KeyHashFromAPIKey("fixture-pinned")
	selection.ExecutionModel = "execution-model"
	recordPrimaryRacingTriggerEvidence(c, selection, "default-model")
	entries := cache.LatencyPenaltySnapshot()
	require.Len(t, entries, 1)
	assert.Equal(t, "execution-model", entries[0].Model)
	assert.Equal(t, autopilot.KeyHashFromAPIKey("fixture-pinned"), entries[0].KeyHash)
	assert.Equal(t, 1, entries[0].SlowStreak)
}
