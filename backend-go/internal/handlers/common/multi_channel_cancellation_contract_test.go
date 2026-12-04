package common_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/autopilot"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMultiChannelCancellationDoesNotRetryOrWriteAProviderError(t *testing.T) {
	for _, tc := range []struct {
		name           string
		cancelBefore   bool
		wantSelections int
	}{
		{name: "canceled before selection", cancelBefore: true},
		{name: "canceled between attempts", wantSelections: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newAffinityTestEnv(t, config.Config{Upstream: []config.UpstreamConfig{
				{Name: "first", ChannelUID: "ch_first", BaseURL: "https://first.example.test", APIKeys: []string{"fixture-first"}, Status: "active"},
				{Name: "second", ChannelUID: "ch_second", BaseURL: "https://second.example.test", APIKeys: []string{"fixture-second"}, Status: "active"},
			}})
			t.Cleanup(fixture.cleanup)
			fixture.scheduler.SetCandidateFilterProvider(func(context.Context, scheduler.ChannelKind, string) (scheduler.CandidateFilterFunc, scheduler.CandidateSelectionObserver) {
				return func(channels []scheduler.ChannelInfo, _ func(scheduler.ChannelInfo) *config.UpstreamConfig, _ func(scheduler.ChannelInfo, *config.UpstreamConfig) bool) ([]scheduler.ChannelInfo, error) {
					return channels, nil
				}, func(string) string { return "fixture-cancel-trace" }
			})
			var outcomes []autopilot.RoutingOutcome
			common.SetRoutingOutcomeRecorderHook(func(traceUID string, value autopilot.RoutingOutcome) {
				assert.Equal(t, "fixture-cancel-trace", traceUID)
				outcomes = append(outcomes, value)
			})
			t.Cleanup(func() { common.SetRoutingOutcomeRecorderHook(nil) })
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", nil))
			if tc.cancelBefore {
				cancel()
			}
			var selections int
			common.HandleMultiChannelFailover(c, &config.EnvConfig{LogLevel: "info"}, fixture.scheduler, scheduler.ChannelKindMessages,
				"Messages", "fixture-session", "fixture-model", false, "",
				func(_ fiber.Ctx, selected *scheduler.SelectionResult) common.MultiChannelAttemptResult {
					selections++
					cancel()
					return common.MultiChannelAttemptResult{Route: selected.Route, Attempted: true, LastError: errors.New("fixture upstream failure")}
				}, nil, func(fiber.Ctx, *common.FailoverError, error) {
					t.Error("a canceled request should not send a final provider error")
				})
			assert.Equal(t, tc.wantSelections, selections)
			assert.False(t, httpbridge.Writer(c).Written())
			assert.Empty(t, recorder.Body.String())
			if tc.cancelBefore {
				assert.Empty(t, outcomes)
				return
			}
			require.Len(t, outcomes, 1)
			assert.True(t, outcomes[0].Terminal)
			assert.Equal(t, "cancelled", outcomes[0].Outcome)
			assert.False(t, outcomes[0].Success)
			assert.False(t, outcomes[0].ChannelFallback)
		})
	}
}
