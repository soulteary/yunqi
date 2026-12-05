package autopilot

import (
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestLearnedLatencyDegradationWithoutSharedCacheKeepsCandidateEligible(t *testing.T) {
	t.Cleanup(config.SwapSharedChannelCompatCacheForTest(nil))
	require.False(t, learnedLatencyDegraded("fixture-channel", "fixture-model", TaskClassWorker))
}
