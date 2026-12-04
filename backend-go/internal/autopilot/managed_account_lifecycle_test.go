package autopilot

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
	"github.com/stretchr/testify/require"
)

func TestManagedAccountRenameAndDeletePreserveManualRoutes(t *testing.T) {
	const account = "acct_fixture"
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	require.NoError(t, os.WriteFile(path, []byte(`{
		"managedAccounts":[{"accountUid":"acct_fixture","name":"Original","credentials":[{"credentialUid":"cred_fixture","apiKey":"local-fixture-key"}]}],
		"upstream":[
			{"accountUid":"acct_fixture","channelUid":"ch_managed","name":"managed","serviceType":"claude","baseUrl":"https://primary.example.test","autoManaged":true,"status":"active","apiKeyConfigs":[{"credentialUid":"cred_fixture","baseUrl":"https://primary.example.test"}]},
			{"accountUid":"acct_fixture","channelUid":"ch_manual","name":"manual","serviceType":"claude","baseUrl":"https://manual.example.test","status":"active","apiKeys":["local-manual-fixture"]}
		]
	}`), 0o600))
	manager, err := config.NewConfigManager(path, filepath.Join(dir, "backups"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	profiles, err := NewProfileStoreWithDB(newTestDB(t))
	require.NoError(t, err)
	managed := newTestProfile("managed-profile", "ch_managed", "messages", "https://primary.example.test")
	managed.AccountUID = account
	older := newTestProfile("legacy-profile", "ch_managed", "messages", "https://primary.example.test")
	manual := newTestProfile("manual-profile", "ch_manual", "messages", "https://manual.example.test")
	for _, entry := range []*KeyEndpointProfile{managed, older, manual} {
		require.NoError(t, profiles.Upsert(entry))
	}
	deps := &AutoManagedDeps{CfgManager: manager, Runner: &AutoDiscoveryRunner{store: profiles}}
	router := httpbridge.Handler(setupAutoManagedRouter(deps))
	request := func(method, suffix, body string, expected int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, "/api/accounts/"+suffix, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equalf(t, expected, w.Code, "%s %s: %s", method, suffix, w.Body.String())
		return w.Body.Bytes()
	}

	request(http.MethodPatch, account, `{`, http.StatusBadRequest)
	request(http.MethodPatch, account, `{"name":" "}`, http.StatusBadRequest)
	var rename struct{ AccountUID, Name string }
	require.NoError(t, json.Unmarshal(request(http.MethodPatch, account, `{"name":" Renamed account "}`, http.StatusOK), &rename))
	require.Equal(t, account, rename.AccountUID)
	require.Equal(t, "Renamed account", rename.Name)
	require.Equal(t, "Renamed account", manager.GetConfig().ManagedAccounts[0].Name)
	require.Len(t, manager.GetAccountChannels(account), 2)

	request(http.MethodDelete, "does-not-exist", "", http.StatusNotFound)
	var deleted struct {
		DeletedChannels int      `json:"deletedChannels"`
		SkippedChannels []string `json:"skippedChannels"`
	}
	require.NoError(t, json.Unmarshal(request(http.MethodDelete, account, "", http.StatusOK), &deleted))
	require.Equal(t, 1, deleted.DeletedChannels)
	require.Equal(t, []string{"ch_manual"}, deleted.SkippedChannels)
	require.Empty(t, manager.GetAccountChannels(account))
	remaining := manager.GetConfig().Upstream
	require.Len(t, remaining, 1)
	require.Equal(t, "ch_manual", remaining[0].ChannelUID)
	require.Equal(t, "https://manual.example.test", remaining[0].BaseURL)
	require.Nil(t, profiles.Get(managed.EndpointUID))
	require.Nil(t, profiles.Get(older.EndpointUID))
	require.NotNil(t, profiles.Get(manual.EndpointUID))
	request(http.MethodDelete, account, "", http.StatusNotFound)
}
