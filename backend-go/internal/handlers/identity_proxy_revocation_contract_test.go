package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/middleware"
	"github.com/stretchr/testify/require"
)

type fixtureIdentityRevocation struct {
	calls       []string
	failAt      string
	epoch       string
	expected    string
	initialize  bool
	fingerprint string
	expiresAt   int64
	synced      []config.IdentitySessionRevocation
}

func (f *fixtureIdentityRevocation) record(operation string) error {
	f.calls = append(f.calls, operation)
	if operation == f.failAt {
		return errors.New("fixture revocation store unavailable")
	}
	return nil
}
func (f *fixtureIdentityRevocation) Prepare(_ context.Context, expected string, initialize bool) (string, error) {
	f.expected, f.initialize = expected, initialize
	return f.epoch, f.record("prepare")
}
func (f *fixtureIdentityRevocation) IsRevoked(context.Context, string) (bool, error) {
	return false, f.record("read")
}
func (f *fixtureIdentityRevocation) Revoke(_ context.Context, fingerprint string, expiresAt int64) error {
	f.fingerprint, f.expiresAt = fingerprint, expiresAt
	return f.record("revoke")
}
func (f *fixtureIdentityRevocation) Sync(_ context.Context, revocations []config.IdentitySessionRevocation) error {
	f.synced = append([]config.IdentitySessionRevocation(nil), revocations...)
	return f.record("sync")
}
func (*fixtureIdentityRevocation) Close() error { return nil }

func newIdentityRevocationHandler(manager *config.ConfigManager, env *config.EnvConfig, principal middleware.AdminPrincipal) http.Handler {
	app := httpbridge.NewApp()
	app.Use(func(c fiber.Ctx) error {
		middleware.SetAdminPrincipal(c, principal)
		return c.Next()
	})
	RegisterIdentityProxyRoutes(app, env, manager)
	return httpbridge.Handler(app)
}

func TestIdentityProxyManagementPreparesSharedRevocationBeforePersisting(t *testing.T) {
	manager := newSettingsTestConfigManager(t)
	manager.CloseWatcher()
	const path = "/identity-proxy"
	const shared = `{"enabled":true,"revocationMode":"shared","issuer":"fixture-idp","trustedCidrs":["192.0.2.0/24"],"allowedOrigins":["https://identity.invalid"],"groupMappings":[{"group":"admins","role":"admin"}]}`
	const secret = "fixture-revocation-secret-with-32-bytes"
	owner := middleware.AdminPrincipal{ID: "fixture-owner", Role: "admin"}
	previous := config.EntryKeyHash("fixture-previously-revoked")
	require.NoError(t, manager.SetIdentityProxyConfig(config.IdentityProxyConfig{}))
	require.NoError(t, manager.RevokeIdentitySession(previous))
	initial := manager.IdentityProxySnapshot()
	for _, tt := range []struct {
		label, body, expected string
		env                   config.EnvConfig
	}{
		{"malformed config", `{`, "invalid_identity_proxy_config", config.EnvConfig{}},
		{"missing shared secret", shared, "invalid_identity_proxy_config", config.EnvConfig{}},
		{"missing shared backend", shared, "shared_revocation_backend_required", config.EnvConfig{IdentityProxySecret: secret}},
		{"invalid local policy", `{"enabled":true,"revocationMode":"local"}`, "invalid_identity_proxy_config", config.EnvConfig{IdentityProxySecret: secret}},
	} {
		t.Run(tt.label, func(t *testing.T) {
			handler := newIdentityRevocationHandler(manager, &tt.env, owner)
			body := expectCredentialHandlerRequest(t, handler, http.MethodPut, path, tt.body, http.StatusBadRequest)
			require.Contains(t, string(body), tt.expected)
			require.Equal(t, initial, manager.IdentityProxySnapshot())
		})
	}
	backend := &fixtureIdentityRevocation{epoch: strings.Repeat("a", 64), failAt: "read"}
	env := &config.EnvConfig{IdentityProxySecret: secret, IdentityProxyRevocations: backend}
	handler := newIdentityRevocationHandler(manager, env, owner)
	body := expectCredentialHandlerRequest(t, handler, http.MethodPut, path, shared, http.StatusServiceUnavailable)
	require.Contains(t, string(body), "identity_proxy_revocation_unavailable")
	require.Equal(t, []string{"prepare", "sync", "read"}, backend.calls)
	require.Equal(t, initial, manager.IdentityProxySnapshot())

	backend.failAt, backend.calls = "", nil
	expectCredentialHandlerRequest(t, handler, http.MethodPut, path, shared, http.StatusOK)
	require.Equal(t, []string{"prepare", "sync", "read"}, backend.calls)
	require.True(t, backend.initialize)
	require.Equal(t, initial.RevokedSessions, backend.synced)
	configured := manager.IdentityProxySnapshot()
	require.True(t, configured.Enabled)
	require.Equal(t, backend.epoch, configured.RevocationEpoch)
	require.Equal(t, "shared", configured.EffectiveRevocationMode())
	require.Equal(t, initial.RevokedSessions, configured.RevokedSessions)
	body = expectCredentialHandlerRequest(t, handler, http.MethodGet, path, "", http.StatusOK)
	var result struct {
		Config                     config.IdentityProxyConfig `json:"config"`
		SecretConfigured           bool                       `json:"secretConfigured"`
		RevokedSessionCount        int                        `json:"revokedSessionCount"`
		SharedRevocationConfigured bool                       `json:"sharedRevocationConfigured"`
	}
	require.NoError(t, json.Unmarshal(body, &result))
	require.True(t, result.SecretConfigured)
	require.True(t, result.SharedRevocationConfigured)
	require.Equal(t, 1, result.RevokedSessionCount)
	require.Empty(t, result.Config.RevokedSessions)
	require.NotContains(t, string(body), previous)
	require.NotContains(t, string(body), secret)
}

func TestIdentityProxyRevocationValidatesRequestsAndKeepsSharedScope(t *testing.T) {
	manager := newSettingsTestConfigManager(t)
	manager.CloseWatcher()
	backend := &fixtureIdentityRevocation{epoch: strings.Repeat("b", 64)}
	require.NoError(t, manager.SetIdentityProxyConfig(config.IdentityProxyConfig{RevocationMode: "shared", RevocationEpoch: backend.epoch}))
	fingerprint := config.EntryKeyHash("fixture-managed-session")
	owner := middleware.AdminPrincipal{ID: "fixture-owner", Role: "admin", Source: "identity_proxy", SessionFingerprint: fingerprint, SessionExpiresAt: time.Now().Add(time.Hour).Unix()}
	viewer := middleware.AdminPrincipal{ID: "fixture-viewer", Role: "viewer"}
	const target, self = "/identity-proxy/sessions/revoke", "/access/session/revoke"
	env := &config.EnvConfig{IdentityProxyRevocations: backend}
	limited := newIdentityRevocationHandler(manager, env, viewer)
	expectCredentialHandlerRequest(t, limited, http.MethodGet, "/identity-proxy", "", http.StatusForbidden)
	expectCredentialHandlerRequest(t, limited, http.MethodPut, "/identity-proxy", `{}`, http.StatusForbidden)
	expectCredentialHandlerRequest(t, limited, http.MethodPost, target, `{}`, http.StatusForbidden)
	expectCredentialHandlerRequest(t, limited, http.MethodPost, self, `{}`, http.StatusForbidden)
	admin := newIdentityRevocationHandler(manager, env, owner)
	for _, invalid := range []string{`{`, `{"sessionFingerprint":"invalid"}`, fmt.Sprintf(`{"sessionFingerprint":%q,"expiresAt":1}`, fingerprint)} {
		expectCredentialHandlerRequest(t, admin, http.MethodPost, target, invalid, http.StatusBadRequest)
	}
	require.Empty(t, backend.calls)
	withoutBackend := newIdentityRevocationHandler(manager, &config.EnvConfig{}, owner)
	expectCredentialHandlerRequest(t, withoutBackend, http.MethodPost, self, "", http.StatusServiceUnavailable)
	for _, operation := range []string{"prepare", "sync", "revoke"} {
		backend.failAt, backend.calls = operation, nil
		body := expectCredentialHandlerRequest(t, admin, http.MethodPost, self, "", http.StatusServiceUnavailable)
		require.Contains(t, string(body), "session_revocation_failed")
		require.Equal(t, operation, backend.calls[len(backend.calls)-1])
		require.Empty(t, manager.IdentityProxySnapshot().RevokedSessions)
	}
	backend.failAt, backend.calls = "", nil
	body := expectCredentialHandlerRequest(t, admin, http.MethodPost, self, "", http.StatusOK)
	require.JSONEq(t, `{"revoked":true,"revocationScope":"shared"}`, string(body))
	require.Equal(t, []string{"prepare", "sync", "revoke"}, backend.calls)
	require.Equal(t, backend.epoch, backend.expected)
	require.False(t, backend.initialize)
	require.Equal(t, fingerprint, backend.fingerprint)
	require.Equal(t, owner.SessionExpiresAt, backend.expiresAt)
	require.Equal(t, []config.IdentitySessionRevocation{{Hash: fingerprint, ExpiresAt: owner.SessionExpiresAt}}, manager.IdentityProxySnapshot().RevokedSessions)
}
