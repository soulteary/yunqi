package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/middleware"
	"github.com/stretchr/testify/require"
)

func TestAdminAccessRejectsInvalidUpdatesWithoutReplacingCredentials(t *testing.T) {
	handler, manager := adminAccessFixture(t, `{}`)
	manager.CloseWatcher()
	const path = "/admin-credentials"
	issued := sendAdminAccessRequest(t, handler, http.MethodPost, path, fixtureOwnerKey,
		`{"key":"fixture-admin-update-key","actorId":"fixture-retained-actor","role":"operator"}`, http.StatusCreated)
	var result struct{ Credential adminCredentialView }
	require.NoError(t, json.Unmarshal(issued.Body.Bytes(), &result))
	before := manager.AdminCredentialsSnapshot()
	for _, tt := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, path, `{`, http.StatusBadRequest},
		{http.MethodPost, path, `{"role":"invalid"}`, http.StatusBadRequest},
		{http.MethodPut, path + "/missing", `{"role":"operator"}`, http.StatusNotFound},
		{http.MethodPut, path + "/" + result.Credential.ID, `{`, http.StatusBadRequest},
		{http.MethodPut, path + "/" + result.Credential.ID, `{"role":"invalid"}`, http.StatusBadRequest},
		{http.MethodPut, "/access/channels/missing/state", `{`, http.StatusBadRequest},
	} {
		sendAdminAccessRequest(t, handler, tt.method, tt.path, fixtureOwnerKey, tt.body, tt.status)
	}
	require.Equal(t, before, manager.AdminCredentialsSnapshot())
	retained, ok := manager.FindAdminCredential("fixture-admin-update-key")
	require.True(t, ok)
	require.Equal(t, "operator", retained.Role)
	require.Equal(t, "fixture-retained-actor", retained.ActorID)
	require.False(t, retained.Disabled)
}

func TestAdminAccessHandlersEnforceRoleWithAnAuthenticatedScopedPrincipal(t *testing.T) {
	manager := newSettingsTestConfigManager(t)
	app := httpbridge.NewApp()
	app.Use(func(c fiber.Ctx) error {
		middleware.SetAdminPrincipal(c, middleware.AdminPrincipal{ID: "fixture-scoped-viewer", Role: "viewer", ChannelUIDs: []string{"only-this-channel"}})
		return c.Next()
	})
	RegisterAdminAccessRoutes(app, &config.EnvConfig{}, manager)
	handler := httpbridge.Handler(app)
	for _, tt := range []struct{ method, path string }{
		{http.MethodGet, "/admin-credentials"}, {http.MethodPost, "/admin-credentials"},
		{http.MethodPut, "/admin-credentials/missing"}, {http.MethodPost, "/admin-credentials/missing/rotate"},
		{http.MethodPut, "/access/channels/only-this-channel/state"},
	} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest(tt.method, tt.path, strings.NewReader(`{}`)))
		require.Equal(t, http.StatusForbidden, res.Code, res.Body.String())
		require.JSONEq(t, `{"error":"admin_permission_denied"}`, res.Body.String())
	}
	require.Empty(t, manager.AdminCredentialsSnapshot())
}
