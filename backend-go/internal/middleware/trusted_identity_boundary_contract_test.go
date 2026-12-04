package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const trustedFixtureSecret = "fixture-proxy-shared-secret-only-for-tests"
const trustedFixtureIssuer = "fixture-identity-provider"
const trustedFixtureSubject = "fixture-subject"
const trustedFixtureSession = "fixture-session"
const trustedFixtureOrigin = "https://console.example.test"

func TestTrustedIdentityRequiresPeerOriginMarkerAndCurrentSession(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		configure          func(*config.IdentityProxyConfig)
		request            func(*http.Request)
		want               int
	}{
		{"trusted read", http.MethodGet, "/api/access/me", nil, nil, http.StatusOK},
		{"trusted scoped write", http.MethodPut, "/api/access/channels/fixture-a/state", nil, nil, http.StatusOK},
		{"disabled identity proxy", http.MethodGet, "/api/access/me", func(c *config.IdentityProxyConfig) { c.Enabled = false }, nil, http.StatusUnauthorized},
		{"outside trusted peer range", http.MethodGet, "/api/access/me", nil, func(r *http.Request) { r.RemoteAddr = "198.51.100.7:4000" }, http.StatusUnauthorized},
		{"invalid shared secret", http.MethodGet, "/api/access/me", nil, func(r *http.Request) { r.Header.Set(IdentitySecretHeader, "fixture-invalid") }, http.StatusUnauthorized},
		{"missing management marker", http.MethodGet, "/api/access/me", nil, func(r *http.Request) { r.Header.Del(IdentityManagementHeader) }, http.StatusUnauthorized},
		{"missing origin on write", http.MethodPut, "/api/access/channels/fixture-a/state", nil, func(r *http.Request) { r.Header.Del("Origin") }, http.StatusUnauthorized},
		{"malformed origin", http.MethodGet, "/api/access/me", nil, func(r *http.Request) { r.Header.Set("Origin", "fixture invalid origin") }, http.StatusUnauthorized},
		{"origin not allowed", http.MethodGet, "/api/access/me", nil, func(r *http.Request) { r.Header.Set("Origin", "https://unlisted.example.test") }, http.StatusUnauthorized},
		{"missing subject", http.MethodGet, "/api/access/me", nil, func(r *http.Request) { r.Header.Del(IdentitySubjectHeader) }, http.StatusUnauthorized},
		{"invalid expiry", http.MethodGet, "/api/access/me", nil, func(r *http.Request) { r.Header.Set(IdentityExpiresHeader, "invalid") }, http.StatusUnauthorized},
		{"expired session", http.MethodGet, "/api/access/me", nil, func(r *http.Request) { r.Header.Set(IdentityExpiresHeader, "1") }, http.StatusUnauthorized},
		{"duration exceeds limit", http.MethodGet, "/api/access/me", nil, func(r *http.Request) {
			r.Header.Set(IdentityExpiresHeader, strconv.FormatInt(time.Now().Add(31*24*time.Hour).Unix(), 10))
		}, http.StatusUnauthorized},
		{"revoked session", http.MethodGet, "/api/access/me", func(c *config.IdentityProxyConfig) {
			c.RevokedSessions = []config.IdentitySessionRevocation{{Hash: config.IdentitySessionHash(trustedFixtureIssuer, trustedFixtureSession)}}
		}, nil, http.StatusUnauthorized},
		{"expired revocation", http.MethodGet, "/api/access/me", func(c *config.IdentityProxyConfig) {
			c.RevokedSessions = []config.IdentitySessionRevocation{{Hash: config.IdentitySessionHash(trustedFixtureIssuer, trustedFixtureSession), ExpiresAt: 1}}
		}, nil, http.StatusOK},
		{"oversize group header", http.MethodGet, "/api/access/me", nil, func(r *http.Request) { r.Header.Set(IdentityGroupsHeader, strings.Repeat("x", 4097)) }, http.StatusUnauthorized},
		{"too many groups", http.MethodGet, "/api/access/me", nil, func(r *http.Request) { r.Header.Set(IdentityGroupsHeader, strings.Repeat("x,", 65)) }, http.StatusUnauthorized},
		{"unmapped groups", http.MethodGet, "/api/access/me", nil, func(r *http.Request) { r.Header.Set(IdentityGroupsHeader, "unmapped") }, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := trustedIdentityFixtureConfig()
			if tc.configure != nil {
				tc.configure(&cfg)
			}
			recorder := callTrustedIdentityFixture(t, cfg, nil, tc.method, tc.path, tc.request)
			require.Equal(t, tc.want, recorder.Code, recorder.Body.String())
			assert.NotContains(t, recorder.Body.String(), trustedFixtureSecret)
			if tc.want == http.StatusOK {
				assert.Contains(t, recorder.Body.String(), `"source":"identity_proxy"`)
				assert.Contains(t, recorder.Body.String(), `"role":"operator"`)
				assert.Contains(t, recorder.Body.String(), `"channelUids":["fixture-a","fixture-b","fixture-z"]`)
			}
		})
	}
}

func TestSharedProxyIdentityFailsClosedWhenRevocationCannotBeChecked(t *testing.T) {
	for _, tc := range []struct {
		name, epoch string
		backend     *trustedRevocationFixture
		wantCalls   []string
		want        int
	}{
		{"backend missing", "fixture-epoch", nil, nil, http.StatusServiceUnavailable},
		{"epoch missing", "", &trustedRevocationFixture{}, nil, http.StatusServiceUnavailable},
		{"prepare failed", "fixture-epoch", &trustedRevocationFixture{fail: "prepare"}, []string{"prepare"}, http.StatusServiceUnavailable},
		{"sync failed", "fixture-epoch", &trustedRevocationFixture{fail: "sync"}, []string{"prepare", "sync"}, http.StatusServiceUnavailable},
		{"lookup failed", "fixture-epoch", &trustedRevocationFixture{fail: "lookup"}, []string{"prepare", "sync", "lookup"}, http.StatusServiceUnavailable},
		{"revoked in backend", "fixture-epoch", &trustedRevocationFixture{revoked: true}, []string{"prepare", "sync", "lookup"}, http.StatusUnauthorized},
		{"available", "fixture-epoch", &trustedRevocationFixture{}, []string{"prepare", "sync", "lookup"}, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := trustedIdentityFixtureConfig()
			cfg.RevocationMode, cfg.RevocationEpoch = "shared", tc.epoch
			var backend config.IdentityRevocationBackend
			if tc.backend != nil {
				backend = tc.backend
			}
			recorder := callTrustedIdentityFixture(t, cfg, backend, http.MethodGet, "/api/access/me", nil)
			require.Equal(t, tc.want, recorder.Code, recorder.Body.String())
			if tc.backend != nil {
				assert.Equal(t, tc.wantCalls, tc.backend.calls)
			}
			if tc.want == http.StatusServiceUnavailable {
				assert.JSONEq(t, `{"error":"identity_proxy_revocation_unavailable"}`, recorder.Body.String())
			} else if tc.want == http.StatusOK {
				assert.Contains(t, recorder.Body.String(), `"revocationScope":"shared"`)
				assert.Equal(t, config.IdentitySessionHash(trustedFixtureIssuer, trustedFixtureSession), tc.backend.fingerprint)
			}
		})
	}
}

func trustedIdentityFixtureConfig() config.IdentityProxyConfig {
	return config.IdentityProxyConfig{Enabled: true, Issuer: trustedFixtureIssuer, TrustedCIDRs: []string{"192.0.2.0/24"},
		AllowedOrigins: []string{trustedFixtureOrigin}, GroupMappings: []config.IdentityGroupMapping{
			{Group: "viewer", Role: "viewer", ChannelUIDs: []string{"fixture-view-only"}},
			{Group: "writers-a", Role: "operator", ChannelUIDs: []string{"fixture-z", "fixture-a"}},
			{Group: "writers-b", Role: "operator", ChannelUIDs: []string{"fixture-b", "fixture-z"}},
		}}
}

func callTrustedIdentityFixture(t *testing.T, cfg config.IdentityProxyConfig, backend config.IdentityRevocationBackend, method, path string,
	mutate func(*http.Request),
) *httptest.ResponseRecorder {
	t.Helper()
	env := &config.EnvConfig{EnableWebUI: true, AdminAccessKey: "fixture-owner-key", IdentityProxySecret: trustedFixtureSecret,
		IdentityProxyConfigLookup: func() config.IdentityProxyConfig { return cfg }, IdentityProxyRevocations: backend}
	app := httpbridge.NewApp()
	app.Use(WebAuthMiddleware(env, nil))
	principal := func(c fiber.Ctx) error {
		assert.Empty(t, httpbridge.GetHeader(c, IdentitySecretHeader))
		assert.Empty(t, httpbridge.GetHeader(c, IdentitySessionHeader))
		httpbridge.JSON(c, http.StatusOK, GetAdminPrincipal(c))
		return nil
	}
	app.Get("/api/access/me", principal)
	app.Put("/api/access/channels/:uid/state", principal)
	request := httptest.NewRequest(method, path, nil)
	request.RemoteAddr = "192.0.2.8:4000"
	request.Header.Set(IdentitySecretHeader, trustedFixtureSecret)
	request.Header.Set(IdentitySubjectHeader, trustedFixtureSubject)
	request.Header.Set(IdentitySessionHeader, trustedFixtureSession)
	request.Header.Set(IdentityExpiresHeader, strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
	request.Header.Set(IdentityManagementHeader, "1")
	request.Header.Set(IdentityGroupsHeader, "viewer, writers-a, , writers-b")
	request.Header.Set("Origin", trustedFixtureOrigin)
	if mutate != nil {
		mutate(request)
	}
	recorder := httptest.NewRecorder()
	httpbridge.Handler(app).ServeHTTP(recorder, request)
	return recorder
}

type trustedRevocationFixture struct {
	calls       []string
	fail        string
	fingerprint string
	revoked     bool
}

func (f *trustedRevocationFixture) Prepare(_ context.Context, epoch string, _ bool) (string, error) {
	return epoch, f.record("prepare")
}

func (f *trustedRevocationFixture) Sync(context.Context, []config.IdentitySessionRevocation) error {
	return f.record("sync")
}

func (f *trustedRevocationFixture) IsRevoked(_ context.Context, fingerprint string) (bool, error) {
	f.fingerprint = fingerprint
	return f.revoked, f.record("lookup")
}

func (*trustedRevocationFixture) Revoke(context.Context, string, int64) error { return nil }
func (*trustedRevocationFixture) Close() error                                { return nil }

func (f *trustedRevocationFixture) record(phase string) error {
	f.calls = append(f.calls, phase)
	if f.fail == phase {
		return errors.New("fixture revocation backend unavailable")
	}
	return nil
}
