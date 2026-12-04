package common_test

import (
	"errors"
	"io"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/racing"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNonStreamRacingRecordsOneDeliveredCompletion(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		waitForShadow, failed bool
	}{
		{name: "primary completion"},
		{name: "shadow cancels primary", waitForShadow: true},
		{name: "shadow completes after primary failure", waitForShadow: true, failed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := racingTestEnv(t, nil)
			primary := racingPrimarySelection(t, env)
			registry := racing.NewRegistry()
			hub := &common.RacingHub{Registry: registry, Sem: racing.NewSemaphore(1), CandidateProvider: racingCandidateList("ch_second")}
			hub.SetBehaviorOverrideForTest(func(string) racing.Behavior { return racing.Behavior{MaxShadows: 1, StreamFloorMs: 200} })
			common.SetRacingHub(hub)
			synctest.Test(t, func(t *testing.T) {
				recorder := httptest.NewRecorder()
				c, _ := httpbridge.TestContext(recorder)
				shadowStarted := make(chan struct{})
				var shadowCalls atomic.Int32
				in := racingInput(env, primary)
				in.IsStream = false
				winner, result := common.RunRacingAttempt(c, func(branch fiber.Ctx, selected *scheduler.SelectionResult) common.MultiChannelAttemptResult {
					if selected == primary {
						if tc.failed {
							select {
							case <-shadowStarted:
							case <-time.After(2 * racing.NonStreamFloorMs * time.Millisecond):
							}
							return common.MultiChannelAttemptResult{Route: selected.Route, Attempted: true, LastError: errors.New("fixture primary failed")}
						}
						if tc.waitForShadow {
							select {
							case <-httpbridge.Request(branch).Context().Done():
							case <-time.After(2 * racing.NonStreamFloorMs * time.Millisecond):
							}
						} else {
							time.Sleep(50 * time.Millisecond)
						}
					} else {
						shadowCalls.Add(1)
						close(shadowStarted)
						time.Sleep(50 * time.Millisecond)
					}
					if !common.RacingClaimClientCommit(branch) {
						return common.MultiChannelAttemptResult{Route: selected.Route, Attempted: true, LastError: common.ErrRacingSuperseded}
					}
					_, err := io.WriteString(httpbridge.Writer(branch), selected.Route.ChannelUID)
					return common.MultiChannelAttemptResult{Route: selected.Route, Attempted: true, Handled: err == nil, LastError: err}
				}, in)
				require.NotNil(t, winner)
				require.NoError(t, result.LastError)
				assert.True(t, result.Handled)
				wantUID := "ch_first"
				if tc.waitForShadow {
					wantUID = "ch_second"
				}
				assert.Equal(t, wantUID, winner.Route.ChannelUID)
				assert.Equal(t, wantUID, recorder.Body.String())
				if tc.waitForShadow {
					assert.EqualValues(t, 1, shadowCalls.Load())
				} else {
					assert.Zero(t, shadowCalls.Load())
				}
				family := racing.FamilyForModel(in.Model)
				assert.Equal(t, 1, registry.SampleCount(family, racing.StageNonStreamComplete))
				assert.Zero(t, registry.SampleCount(family, racing.StageStreamFirstContent))
			})
		})
	}
}
