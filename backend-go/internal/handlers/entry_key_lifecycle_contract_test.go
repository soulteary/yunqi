package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestEntryKeyManagementPreservesPrincipalAndShowsSecretOnlyWhenIssued(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.json")
	manager, err := config.NewConfigManager(file, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	manager.CloseWatcher()
	app := httpbridge.NewApp()
	RegisterEntryKeyRoutes(app, manager)
	handler := httpbridge.Handler(app)
	const path = "/entry-keys"
	const principal, supplied = "fixture-team", "fixture-entry-key-private"
	first := expectCredentialHandlerRequest(t, handler, http.MethodPost, path,
		`{"principalId":"fixture-team","key":"`+supplied+`","models":["fixture-*"],"channelUids":["main"],"cidrs":["192.0.2.0/24"]}`, http.StatusCreated)
	var issued struct {
		EntryKey entryKeyView `json:"entryKey"`
		Key      string       `json:"key"`
	}
	require.NoError(t, json.Unmarshal(first, &issued))
	require.Equal(t, supplied, issued.Key)
	require.Equal(t, principal, issued.EntryKey.PrincipalID)
	require.NotEmpty(t, issued.EntryKey.ID)
	require.NotContains(t, string(first), config.EntryKeyHash(supplied))
	var generated struct {
		EntryKey entryKeyView `json:"entryKey"`
		Key      string       `json:"key"`
	}
	require.NoError(t, json.Unmarshal(expectCredentialHandlerRequest(t, handler, http.MethodPost, path,
		`{"principalId":"fixture-generated"}`, http.StatusCreated), &generated))
	require.True(t, strings.HasPrefix(generated.Key, "yq_"))
	require.NotEqual(t, issued.EntryKey.ID, generated.EntryKey.ID)
	beforeRejected := manager.EntryKeysSnapshot()
	for _, tt := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, path, `{`, http.StatusBadRequest},
		{http.MethodPost, path, `{"principalId":"fixture-duplicate","key":"` + supplied + `"}`, http.StatusBadRequest},
		{http.MethodPut, path + "/" + issued.EntryKey.ID, `{`, http.StatusBadRequest},
		{http.MethodPut, path + "/" + issued.EntryKey.ID, `{"principalId":"different-principal"}`, http.StatusBadRequest},
		{http.MethodPut, path + "/" + issued.EntryKey.ID, `{"cidrs":["invalid"]}`, http.StatusBadRequest},
		{http.MethodPut, path + "/missing", `{}`, http.StatusNotFound},
		{http.MethodPost, path + "/missing/rotate", `{}`, http.StatusNotFound},
	} {
		expectCredentialHandlerRequest(t, handler, tt.method, tt.path, tt.body, tt.status)
	}
	require.Equal(t, beforeRejected, manager.EntryKeysSnapshot())
	updated := expectCredentialHandlerRequest(t, handler, http.MethodPut, path+"/"+issued.EntryKey.ID,
		`{"models":["fixture-one"],"channelUids":["replacement"],"cidrs":["198.51.100.0/24"],"disabled":true}`, http.StatusOK)
	require.NotContains(t, string(updated), supplied)
	old, ok := manager.FindEntryKey(supplied)
	require.True(t, ok)
	require.False(t, old.ValidNow(time.Now()))
	require.Equal(t, principal, old.PrincipalID)
	var rotated struct {
		EntryKey entryKeyView `json:"entryKey"`
		Key      string       `json:"key"`
	}
	require.NoError(t, json.Unmarshal(expectCredentialHandlerRequest(t, handler, http.MethodPost,
		path+"/"+issued.EntryKey.ID+"/rotate", `{}`, http.StatusCreated), &rotated))
	require.NotEqual(t, issued.EntryKey.ID, rotated.EntryKey.ID)
	require.NotEqual(t, supplied, rotated.Key)
	require.Equal(t, principal, rotated.EntryKey.PrincipalID)
	require.False(t, rotated.EntryKey.Disabled)
	require.Equal(t, []string{"fixture-one"}, rotated.EntryKey.Models)
	require.Equal(t, []string{"replacement"}, rotated.EntryKey.ChannelUIDs)
	require.Equal(t, []string{"198.51.100.0/24"}, rotated.EntryKey.CIDRs)

	listed := expectCredentialHandlerRequest(t, handler, http.MethodGet, path, "", http.StatusOK)
	persisted, err := os.ReadFile(file)
	require.NoError(t, err)
	for _, raw := range []string{supplied, generated.Key, rotated.Key} {
		require.NotContains(t, string(listed), raw)
		require.NotContains(t, string(listed), config.EntryKeyHash(raw))
		require.NotContains(t, string(persisted), raw)
		require.Contains(t, string(persisted), config.EntryKeyHash(raw))
	}
	require.Len(t, manager.EntryKeysSnapshot(), 3)
	fresh, ok := manager.FindEntryKey(rotated.Key)
	require.True(t, ok)
	require.True(t, fresh.ValidNow(time.Now()))
	require.Equal(t, principal, fresh.PrincipalID)
	old, ok = manager.FindEntryKey(supplied)
	require.True(t, ok)
	require.True(t, old.Disabled)
}

func expectCredentialHandlerRequest(t *testing.T, handler http.Handler, method, path, body string, expected int) []byte {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request = request.WithContext(config.WithManagementAudit(request.Context(), config.ManagementAuditContext{
		OperationID: "op_credential_fixture", ActorID: "fixture-admin", Action: "Manage credentials",
	}))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	require.Equal(t, expected, response.Code, "%s %s: %s", method, path, response.Body.String())
	return response.Body.Bytes()
}
