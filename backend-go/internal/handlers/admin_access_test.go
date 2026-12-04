package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/middleware"
	"github.com/stretchr/testify/require"
)

const fixtureOwnerKey = "fixture-owner-key"

func adminAccessFixture(t *testing.T, initialConfig string) (http.Handler, *config.ConfigManager) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(path, []byte(initialConfig), 0600))
	manager, err := config.NewConfigManager(path, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	env := &config.EnvConfig{
		EnableWebUI:           true,
		AdminAccessKey:        fixtureOwnerKey,
		ManagedAdminKeyLookup: manager.FindAdminCredential,
	}
	router := httpbridge.NewApp()
	router.Use(middleware.WebAuthMiddleware(env, manager))
	RegisterAdminAccessRoutes(router.Group("/api"), env, manager)
	return httpbridge.Handler(router), manager
}

func sendAdminAccessRequest(t *testing.T, handler http.Handler, method, path, key, body string, status int) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, "/api"+path, strings.NewReader(body))
	request.Header.Set("X-API-Key", key)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	require.Equal(t, status, response.Code, "%s %s: %s", method, path, response.Body.String())
	return response
}

func TestAdminAccessCredentialLifecycle(t *testing.T) {
	handler, manager := adminAccessFixture(t, `{}`)
	type credentialResponse struct {
		Credential adminCredentialView `json:"credential"`
		Key        string              `json:"key"`
	}
	const (
		collection = "/admin-credentials"
		me         = "/access/me"
	)
	res := sendAdminAccessRequest(t, handler, http.MethodPost, collection, fixtureOwnerKey, `{"role":"viewer"}`, http.StatusCreated)
	require.Equal(t, "no-store", res.Header().Get("Cache-Control"))
	var created credentialResponse
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &created))
	require.True(t, strings.HasPrefix(created.Key, "yqa_"))
	require.NotEmpty(t, created.Credential.ID)
	require.NotEmpty(t, created.Credential.ActorID)
	require.Equal(t, "viewer", created.Credential.Role)
	path := collection + "/" + created.Credential.ID

	res = sendAdminAccessRequest(t, handler, http.MethodGet, collection, fixtureOwnerKey, "", http.StatusOK)
	require.NotContains(t, res.Body.String(), created.Key)
	require.NotContains(t, res.Body.String(), config.EntryKeyHash(created.Key))
	var list struct{ Credentials []adminCredentialView }
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &list))
	require.Equal(t, []adminCredentialView{created.Credential}, list.Credentials)

	res = sendAdminAccessRequest(t, handler, http.MethodPut, path, fixtureOwnerKey, `{"actorId":"different","role":"operator"}`, http.StatusBadRequest)
	require.JSONEq(t, `{"error":"actor_is_immutable"}`, res.Body.String())
	sendAdminAccessRequest(t, handler, http.MethodPut, path, fixtureOwnerKey, `{"role":"operator"}`, http.StatusOK)

	res = sendAdminAccessRequest(t, handler, http.MethodPost, path+"/rotate", fixtureOwnerKey, "", http.StatusCreated)
	require.Equal(t, "no-store", res.Header().Get("Cache-Control"))
	var rotated credentialResponse
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &rotated))
	require.NotEqual(t, created.Key, rotated.Key)
	require.NotEqual(t, created.Credential.ID, rotated.Credential.ID)
	require.Equal(t, created.Credential.ActorID, rotated.Credential.ActorID)
	require.Equal(t, "operator", rotated.Credential.Role)
	sendAdminAccessRequest(t, handler, http.MethodGet, me, created.Key, "", http.StatusUnauthorized)
	res = sendAdminAccessRequest(t, handler, http.MethodGet, me, rotated.Key, "", http.StatusOK)
	var principal middleware.AdminPrincipal
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &principal))
	require.Equal(t, "admin:"+created.Credential.ActorID, principal.ID)
	require.Equal(t, "operator", principal.Role)

	oldRecord, exists := manager.FindAdminCredential(created.Key)
	require.True(t, exists)
	require.True(t, oldRecord.Disabled)
	newRecord, exists := manager.FindAdminCredential(rotated.Key)
	require.True(t, exists)
	require.False(t, newRecord.Disabled)

	res = sendAdminAccessRequest(t, handler, http.MethodPost, collection, fixtureOwnerKey, `{"key":"fixture-owner-key","role":"admin"}`, http.StatusBadRequest)
	require.JSONEq(t, `{"error":"environment_owner_is_immutable"}`, res.Body.String())
	res = sendAdminAccessRequest(t, handler, http.MethodPost, collection+"/missing/rotate", fixtureOwnerKey, "", http.StatusNotFound)
	require.JSONEq(t, `{"error":"credential_not_found"}`, res.Body.String())
}

func TestAdminAccessScopedChannelState(t *testing.T) {
	handler, manager := adminAccessFixture(t, `{
		"upstream":[{"channelUid":"owned","name":"Owned","serviceType":"claude","baseUrl":"https://owned.invalid","apiKeys":["fixture-upstream-key"],"status":"active"}],
		"chatUpstream":[{"channelUid":"other","name":"Other","serviceType":"openai","baseUrl":"https://other.invalid","apiKeys":["fixture-other-key"],"status":"active"}]
	}`)
	const operatorKey = "fixture-scoped-operator"
	sendAdminAccessRequest(t, handler, http.MethodPost, "/admin-credentials", fixtureOwnerKey,
		`{"key":"fixture-scoped-operator","actorId":"operator","role":"operator","channelUids":["owned"]}`, http.StatusCreated)
	res := sendAdminAccessRequest(t, handler, http.MethodGet, "/access/channels", operatorKey, "", http.StatusOK)
	require.NotContains(t, res.Body.String(), "fixture-upstream-key")
	var list struct {
		Channels []struct{ ChannelUID, Kind, Name, Status string }
	}
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &list))
	require.Len(t, list.Channels, 1)
	require.Equal(t, "owned", list.Channels[0].ChannelUID)
	require.Equal(t, "messages", list.Channels[0].Kind)
	require.Equal(t, "active", list.Channels[0].Status)

	const change = `{"status":"disabled"}`
	sendAdminAccessRequest(t, handler, http.MethodPut, "/access/channels/other/state", operatorKey, change, http.StatusForbidden)
	sendAdminAccessRequest(t, handler, http.MethodPut, "/access/channels/owned/state", operatorKey, `{"status":"unknown"}`, http.StatusBadRequest)
	res = sendAdminAccessRequest(t, handler, http.MethodPut, "/access/channels/owned/state", operatorKey, change, http.StatusOK)
	require.JSONEq(t, `{"channelUid":"owned","status":"disabled"}`, res.Body.String())
	owned := manager.GetUpstreamByUID("Messages", "owned")
	other := manager.GetUpstreamByUID("Chat", "other")
	require.NotNil(t, owned)
	require.NotNil(t, other)
	require.Equal(t, "disabled", config.GetChannelAdminState(owned))
	require.Equal(t, "active", config.GetChannelAdminState(other))
}
