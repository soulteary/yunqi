package common

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpstreamSelectionHandlesOpenAndOccupiedHalfOpenCircuits(t *testing.T) {
	const endpoint, primary, backup = "https://example.test", "fixture-primary", "fixture-backup"
	const service = "openai"
	for _, tc := range []struct {
		name, wantKey   string
		opens, releases bool
		wantWait        time.Duration
	}{
		{name: "open key immediately skipped", opens: true, wantKey: backup},
		{name: "occupied probe times out", wantKey: backup, wantWait: halfOpenProbeWaitTimeout},
		{name: "released probe is taken", releases: true, wantKey: primary, wantWait: 2 * halfOpenProbePollInterval},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, sch, mm, cleanup := newTestFailoverDependencies(t, config.UpstreamConfig{
				Name: "fixture", ChannelUID: "fixture-circuit", Status: "active", ServiceType: service, BaseURL: endpoint,
				APIKeys: []string{primary, backup},
			})
			t.Cleanup(cleanup)
			channel := cfg.GetConfig().Upstream[0]
			synctest.Test(t, func(t *testing.T) {
				serviceType := scheduler.NormalizedMetricsServiceType(scheduler.ChannelKindMessages, service)
				if tc.opens {
					mm.RecordFailureWithClass(endpoint, primary, serviceType, "", metrics.FailureClassOverloaded)
					require.Equal(t, metrics.CircuitStateOpen, mm.GetKeyCircuitState(endpoint, primary, serviceType))
				} else {
					mm.MoveKeyToHalfOpen(endpoint, primary, serviceType)
					require.True(t, mm.TryAcquireProbe(endpoint, primary, serviceType))
					defer mm.ReleaseProbe(endpoint, primary, serviceType)
					if tc.releases {
						go func() {
							time.Sleep(2 * halfOpenProbePollInterval)
							mm.ReleaseProbe(endpoint, primary, serviceType)
						}()
					}
				}
				const payload = `{"model":"fixture-model","messages":[{"role":"user","content":"hello"}]}`
				c, _ := httpbridge.TestContext(httptest.NewRecorder())
				httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(payload)))
				buildErr := errors.New("fixture reached request construction")
				var selected []string
				started := time.Now()
				handled, _, _, _, _, err := TryUpstreamWithAllKeys(
					c, &config.EnvConfig{}, cfg, sch, scheduler.ChannelKindMessages, "Messages", mm, &channel,
					BuildDefaultURLResults([]string{endpoint}), []byte(payload), nil, false,
					func(_ *config.UpstreamConfig, failed map[string]bool) (string, error) {
						if !failed[primary] {
							return primary, nil
						}
						return backup, nil
					},
					func(_ fiber.Ctx, _ *config.UpstreamConfig, key string) (*http.Request, error) {
						selected = append(selected, key)
						return nil, buildErr
					},
					nil, nil, nil,
					func(fiber.Ctx, *http.Response, *config.UpstreamConfig, string, []byte) (*types.Usage, error) {
						t.Error("test should stop before transport")
						return nil, nil
					},
					"fixture-model", "", 0, sch.GetChannelLogStore(scheduler.ChannelKindMessages),
				)
				assert.False(t, handled)
				assert.ErrorIs(t, err, buildErr)
				assert.Equal(t, []string{tc.wantKey}, selected)
				assert.InDelta(t, tc.wantWait, time.Since(started), float64(halfOpenProbePollInterval))
				if tc.releases {
					assert.True(t, mm.TryAcquireProbe(endpoint, primary, serviceType), "request construction error should return its probe slot")
				}
			})
		})
	}
}
