package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/entrylease"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProxyAdmissionReportsSharedCapacityAndBackendFailures(t *testing.T) {
	for _, tc := range []struct {
		name, detail, retry string
		backend             *proxyAdmissionFixture
		status              int
	}{
		{"missing backend", "proxy_shared_admission_unavailable", "", nil, http.StatusServiceUnavailable},
		{"unavailable backend", "proxy_shared_admission_unavailable", "", &proxyAdmissionFixture{err: entrylease.ErrUnavailable}, http.StatusServiceUnavailable},
		{"concurrency exhausted", "proxy_concurrency_exceeded", "2", &proxyAdmissionFixture{err: entrylease.ErrConcurrency, retry: 1500 * time.Millisecond}, http.StatusTooManyRequests},
		{"request rate exceeded", "proxy_rpm_exceeded", "1", &proxyAdmissionFixture{err: entrylease.ErrRPM}, http.StatusTooManyRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newSharedProxyFixtureEnv()
			if tc.backend != nil {
				env.ProxyRedisAdmission = tc.backend
			}
			recorder := runProxyAdmissionFixture(env, http.MethodPost, "/v1/messages", func(c fiber.Ctx) error {
				t.Error("shared admission refusal reached downstream")
				return nil
			})
			require.Equal(t, tc.status, recorder.Code, recorder.Body.String())
			assert.JSONEq(t, `{"error":"`+tc.detail+`"}`, recorder.Body.String())
			assert.Equal(t, tc.retry, recorder.Header().Get("Retry-After"))
			if tc.backend != nil {
				assert.Equal(t, 1, tc.backend.acquisitions)
				assert.Equal(t, 0, tc.backend.releases)
			}
		})
	}
}

func TestProxyAdmissionPassesSharedLeaseContextAndReleasesAfterHandler(t *testing.T) {
	backend := &proxyAdmissionFixture{}
	env := newSharedProxyFixtureEnv()
	env.ProxyRedisAdmission = backend
	recorder := runProxyAdmissionFixture(env, http.MethodPost, "/v1/messages", func(c fiber.Ctx) error {
		assert.Equal(t, "fixture shared lease", httpbridge.Request(c).Context().Value(proxyAdmissionMarker{}))
		assert.Equal(t, "principal:fixture-principal", GetPrincipalID(c))
		assert.Equal(t, 1, backend.acquisitions)
		assert.Zero(t, backend.releases)
		httpbridge.Text(c, http.StatusOK, "fixture downstream replied")
		return nil
	})
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Equal(t, "fixture downstream replied", recorder.Body.String())
	assert.Equal(t, "principal:fixture-principal", backend.principal)
	assert.Equal(t, 2, backend.concurrent)
	assert.Equal(t, 17, backend.rpm)
	assert.Equal(t, 1, backend.releases)
}

func TestProxyAdmissionAllowsAuthenticatedBudgetReadDuringSharedCapacityFailure(t *testing.T) {
	backend := &proxyAdmissionFixture{err: entrylease.ErrUnavailable}
	env := newSharedProxyFixtureEnv()
	env.ProxyRedisAdmission = backend
	recorder := runProxyAdmissionFixture(env, http.MethodGet, "/v1/budget", func(c fiber.Ctx) error {
		assert.Equal(t, "principal:fixture-principal", GetPrincipalID(c))
		httpbridge.Text(c, http.StatusOK, "fixture self accounting")
		return nil
	})
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Equal(t, "fixture self accounting", recorder.Body.String())
	assert.Zero(t, backend.acquisitions)
}

func newSharedProxyFixtureEnv() *config.EnvConfig {
	return &config.EnvConfig{ProxyAccessKey: "fixture-proxy-key", ProxyMaxConcurrency: 2,
		ProxyPrincipalIDs: map[string]string{"fixture-proxy-key": "fixture-principal"},
		ProxyRedisURL:     "redis://fixture.invalid", ProxyRedisMaxRPM: 17}
}

func runProxyAdmissionFixture(env *config.EnvConfig, method, path string, next fiber.Handler) *httptest.ResponseRecorder {
	app := httpbridge.NewApp()
	app.Use(ProxyAdmissionMiddleware(env))
	if method == http.MethodGet {
		app.Get(path, next)
	} else {
		app.Post(path, next)
	}
	request := httptest.NewRequest(method, path, nil)
	request.Header.Set("X-Api-Key", "fixture-proxy-key")
	recorder := httptest.NewRecorder()
	httpbridge.Handler(app).ServeHTTP(recorder, request)
	return recorder
}

type proxyAdmissionMarker struct{}

type proxyAdmissionFixture struct {
	err                    error
	retry                  time.Duration
	principal              string
	concurrent, rpm        int
	acquisitions, releases int
}

func (f *proxyAdmissionFixture) AcquireContext(ctx context.Context, principal string, concurrent, rpm int) (context.Context, func(), time.Duration, error) {
	f.acquisitions++
	f.principal, f.concurrent, f.rpm = principal, concurrent, rpm
	if f.err != nil {
		return nil, nil, f.retry, f.err
	}
	return context.WithValue(ctx, proxyAdmissionMarker{}, "fixture shared lease"), func() { f.releases++ }, 0, nil
}

func (*proxyAdmissionFixture) Close() error { return nil }
