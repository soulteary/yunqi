package common_test

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/racing"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRacingKeepsPinnedOrImageRequestsOnSelectedChannel(t *testing.T) {
	env := racingTestEnv(t, nil)
	primary := racingPrimarySelection(t, env)
	hub := &common.RacingHub{Registry: racing.NewRegistry(), Sem: racing.NewSemaphore(1)}
	hub.SetBehaviorOverrideForTest(func(string) racing.Behavior {
		t.Error("request unexpectedly armed racing")
		return racing.Behavior{}
	})
	common.SetRacingHub(hub)

	for _, tc := range []struct {
		name  string
		setup func(fiber.Ctx, *common.RacingAttemptInput)
	}{
		{"explicit channel", func(c fiber.Ctx, _ *common.RacingAttemptInput) {
			httpbridge.Request(c).Header.Set("X-Channel", primary.Route.ChannelUID)
		}},
		{"strict session", func(_ fiber.Ctx, in *common.RacingAttemptInput) {
			in.SelectionOptions.StrictSession = &session.StrictLease{}
		}},
		{"inline image", func(_ fiber.Ctx, in *common.RacingAttemptInput) {
			in.HasImageContent = true
		}},
		{"image endpoint", func(_ fiber.Ctx, in *common.RacingAttemptInput) {
			in.Kind = scheduler.ChannelKindImages
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newRacingFiberContext()
			in := racingInput(env, primary)
			tc.setup(c, &in)

			calls := 0
			selected, result := common.RunRacingAttempt(c, func(_ fiber.Ctx, sel *scheduler.SelectionResult) common.MultiChannelAttemptResult {
				calls++
				return common.MultiChannelAttemptResult{Handled: true, Route: sel.Route}
			}, in)
			assert.Same(t, primary, selected)
			assert.True(t, result.Handled)
			assert.Equal(t, 1, calls)
		})
	}
}

func TestRacingSkipsShadowAfterFirstContentOrAtConcurrencyLimit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first bool
		busy  bool
	}{
		{name: "primary already delivered content", first: true},
		{name: "shadow capacity exhausted", busy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := racingTestEnv(t, nil)
			primary := racingPrimarySelection(t, env)
			var candidateQueries, behaviorCalls atomic.Int32
			hub := &common.RacingHub{
				Registry: racing.NewRegistry(), Sem: racing.NewSemaphore(1),
				CandidateProvider: func(model, kind string) []autopilot.RoutingCandidate {
					candidateQueries.Add(1)
					return racingCandidateList("ch_second")(model, kind)
				},
			}
			hub.SetBehaviorOverrideForTest(func(string) racing.Behavior {
				behaviorCalls.Add(1)
				return racing.Behavior{MaxShadows: 1, StreamFloorMs: 10}
			})
			if tc.busy {
				require.True(t, hub.Sem.TryAcquire())
				defer hub.Sem.Release()
			}
			common.SetRacingHub(hub)

			synctest.Test(t, func(t *testing.T) {
				c := newRacingFiberContext()
				selected, result := common.RunRacingAttempt(c, func(branch fiber.Ctx, sel *scheduler.SelectionResult) common.MultiChannelAttemptResult {
					if tc.first {
						common.StartStreamTimeoutObservation(branch, metrics.NewChannelLogStore(), "fixture", "request", time.Now())
						require.NoError(t, common.MarkStreamFirstContent(branch))
					}
					time.Sleep(50 * time.Millisecond)
					handled := common.RacingClaimClientCommit(branch)
					return common.MultiChannelAttemptResult{Route: sel.Route, Handled: handled}
				}, racingInput(env, primary))
				assert.Same(t, primary, selected)
				assert.True(t, result.Handled)
				assert.EqualValues(t, 1, behaviorCalls.Load())
				assert.Zero(t, candidateQueries.Load())
			})
		})
	}
}
