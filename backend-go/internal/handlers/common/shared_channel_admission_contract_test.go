package common

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/entrylease"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type sharedAdmissionFixtureKey struct{}

type sharedAdmissionFixture struct {
	acquire func(context.Context, string, int, int, time.Duration) (context.Context, func(), time.Duration, error)
}

func (f sharedAdmissionFixture) AcquireWindowContext(ctx context.Context, key string, concurrency, rpm int, window time.Duration) (context.Context, func(), time.Duration, error) {
	return f.acquire(ctx, key, concurrency, rpm, window)
}

func (sharedAdmissionFixture) Close() error { return nil }

func TestSharedChannelAdmissionBindsAndReleasesAttemptContext(t *testing.T) {
	channel := config.UpstreamConfig{
		Name: "fixture", ChannelUID: "fixture-physical", Status: "active", ServiceType: "claude",
		BaseURL: "https://example.test", APIKeys: []string{"fixture-key"}, RateLimitMaxConcurrent: 3, RateLimitRPM: 23, RateLimitWindowMinutes: 30,
	}
	cfg, sch, mm, cleanup := newTestFailoverDependencies(t, channel)
	t.Cleanup(cleanup)
	env := &config.EnvConfig{ProxyRedisSharedRouting: true}
	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	const fixture = `{"model":"fixture-model","messages":[{"role":"user","content":"hello"}]}`
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(fixture)))
	parent := httpbridge.Request(c).Context()
	var calls, releases, builds int
	env.SharedRoutingAdmission = sharedAdmissionFixture{acquire: func(ctx context.Context, key string, concurrency, rpm int, window time.Duration) (context.Context, func(), time.Duration, error) {
		calls++
		assert.Equal(t, "channel:fixture-physical", key)
		assert.Equal(t, 3, concurrency)
		assert.Equal(t, 23, rpm)
		assert.Equal(t, 30*time.Second, window)
		return context.WithValue(ctx, sharedAdmissionFixtureKey{}, true), func() { releases++ }, 0, nil
	}}
	buildErr := errors.New("fixture local construction failure")
	runtimeChannel := cfg.GetConfig().Upstream[0]
	handled, _, _, _, _, err := TryUpstreamWithAllKeys(
		c, env, cfg, sch, scheduler.ChannelKindMessages, "Messages", mm, &runtimeChannel,
		BuildDefaultURLResults([]string{channel.BaseURL}), []byte(fixture), nil, false,
		func(upstream *config.UpstreamConfig, failed map[string]bool) (string, error) {
			return cfg.GetNextAPIKey(upstream, failed, "Messages")
		},
		func(c fiber.Ctx, _ *config.UpstreamConfig, _ string) (*http.Request, error) {
			builds++
			assert.Equal(t, true, httpbridge.Request(c).Context().Value(sharedAdmissionFixtureKey{}))
			assert.Zero(t, releases)
			return nil, buildErr
		},
		nil, nil, nil,
		func(fiber.Ctx, *http.Response, *config.UpstreamConfig, string, []byte) (*types.Usage, error) {
			t.Error("unexpected upstream response")
			return nil, nil
		},
		"fixture-model", "", 0, sch.GetChannelLogStore(scheduler.ChannelKindMessages),
	)
	assert.ErrorIs(t, err, buildErr)
	assert.False(t, handled)
	assert.Equal(t, 1, calls)
	assert.Equal(t, 1, builds)
	assert.Equal(t, 1, releases)
	assert.Equal(t, parent, httpbridge.Request(c).Context())
}

func TestSharedChannelAdmissionRendersCapacityAndUnavailableErrors(t *testing.T) {
	for _, tc := range []struct {
		name, retryAfter, response string
		cause                      error
		status                     int
	}{
		{name: "capacity exhausted", cause: entrylease.ErrRPM, status: http.StatusTooManyRequests, retryAfter: "2", response: "channel_capacity_exceeded"},
		{name: "admission not configured", cause: entrylease.ErrUnavailable, status: http.StatusServiceUnavailable, response: "channel_shared_admission_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writer := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(writer)
			env := &config.EnvConfig{}
			if tc.cause == entrylease.ErrRPM {
				env.SharedRoutingAdmission = sharedAdmissionFixture{acquire: func(_ context.Context, _ string, _, _ int, window time.Duration) (context.Context, func(), time.Duration, error) {
					assert.Equal(t, time.Minute, window)
					return nil, nil, 1500 * time.Millisecond, tc.cause
				}}
			}
			release, err := acquireSharedChannel(c, env, &config.UpstreamConfig{ChannelUID: "fixture-channel"})
			require.ErrorIs(t, err, tc.cause)
			assert.Nil(t, release)
			require.True(t, HandleEntryBudgetError(c, err))
			assert.Equal(t, tc.status, writer.Code)
			assert.Equal(t, tc.retryAfter, writer.Header().Get("Retry-After"))
			assert.Equal(t, tc.response, gjson.GetBytes(writer.Body.Bytes(), "error.type").String())
		})
	}
}
