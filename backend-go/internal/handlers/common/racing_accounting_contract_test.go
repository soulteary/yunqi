package common

import (
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/racing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRacingAbandonsEmptyStreamOnlyForSupersededBranch(t *testing.T) {
	gate := racing.NewGate()
	primary, _ := httpbridge.TestContext(httptest.NewRecorder())
	shadow, _ := httpbridge.TestContext(httptest.NewRecorder())
	setBranchContext(primary, gate, racing.RolePrimary, 0)
	setBranchContext(shadow, gate, racing.RoleShadow, 1)
	assert.False(t, racingIsShadow(primary))
	assert.True(t, racingIsShadow(shadow))
	assert.False(t, racingSupersededOrCanceledEmptyStream(shadow, ErrEmptyStreamResponse))
	require.True(t, gate.ClaimBy(0))
	assert.True(t, racingSupersededOrCanceledEmptyStream(shadow, ErrEmptyStreamResponse))
	assert.False(t, racingSupersededOrCanceledEmptyStream(primary, ErrEmptyStreamResponse))
	assert.False(t, racingSupersededOrCanceledEmptyStream(shadow, errors.New("fixture upstream failure")))
}

func TestRacingCostUsesSelectedCredentialAndChannelMultiplier(t *testing.T) {
	channelMultiplier := 1.5
	groupMultiplier := 2.0
	legacyMultiplier := 3.0
	invalidMultiplier := 0.0
	upstream := &config.UpstreamConfig{
		CostMultiplier: &channelMultiplier,
		APIKeys:        []string{"fixture-explicit", "fixture-legacy", "fixture-invalid"},
		APIKeyConfigs: []config.APIKeyConfig{
			{Key: "fixture-explicit", KeyUID: "fixture-uid", GroupMultiplier: &groupMultiplier},
			{Key: "fixture-legacy", GroupMultiplier: &legacyMultiplier},
			{Key: "fixture-invalid", KeyUID: "fixture-invalid-uid", GroupMultiplier: &invalidMultiplier},
		},
	}
	assert.Equal(t, 3.0, racingEffectiveCostMultiplier(upstream, " fixture-uid "))
	assert.Equal(t, 4.5, racingEffectiveCostMultiplier(upstream, "kh_"+autopilot.KeyHashFromAPIKey("fixture-legacy")))
	assert.Equal(t, 1.5, racingEffectiveCostMultiplier(upstream, "fixture-invalid-uid"))
	assert.Equal(t, 1.5, racingEffectiveCostMultiplier(upstream, ""))
	assert.Equal(t, 1.5, racingEffectiveCostMultiplier(upstream, "fixture-unknown-uid"))
	assert.Equal(t, 1.0, racingEffectiveCostMultiplier(nil, "fixture-uid"))
}

func TestNonStreamRacingUsesResponseHeaderCeilingAndRecordsCompletion(t *testing.T) {
	in := &RacingAttemptInput{EnvCfg: &config.EnvConfig{ResponseHeaderTimeout: 7}}
	assert.Equal(t, 1250, racingNonStreamCeilingMs(in, &config.UpstreamConfig{ResponseHeaderTimeoutMs: 1250}))
	assert.Equal(t, config.GetRuntimeResponseHeaderTimeoutMs(7000), racingNonStreamCeilingMs(in, &config.UpstreamConfig{}))

	previous := getRacingHub()
	t.Cleanup(func() { SetRacingHub(previous) })
	registry := racing.NewRegistry()
	SetRacingHub(&RacingHub{Registry: registry})
	recordRacingNonStreamSample(racing.FamilyClaude, time.Now().Add(time.Hour))
	assert.Zero(t, registry.SampleCount(racing.FamilyClaude, racing.StageNonStreamComplete))
	recordRacingNonStreamSample(racing.FamilyClaude, time.Now().Add(-time.Second))
	assert.Equal(t, 1, registry.SampleCount(racing.FamilyClaude, racing.StageNonStreamComplete))
	assert.Zero(t, registry.SampleCount(racing.FamilyClaude, racing.StageStreamFirstContent))
}
