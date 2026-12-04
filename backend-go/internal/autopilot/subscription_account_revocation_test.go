package autopilot

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestNewAPISubscriptionRevocationRemovesOnlyOwnedCredentials(t *testing.T) {
	const uid, channelUID = "sub-revoke", "ch-revoke"
	const primary, secondary, unrelated = "fixture-primary", "fixture-secondary", "fixture-unrelated"
	const primaryKey, secondaryKey, foreignKey = "fixture-primary-key", "fixture-secondary-key", "fixture-foreign-key"
	type upstreamCall struct{ method, path, auth, userID string }
	var calls []upstreamCall
	var callsMu sync.Mutex
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := upstreamCall{r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("New-Api-User")}
		callsMu.Lock()
		calls = append(calls, call)
		callsMu.Unlock()
		if r.URL.Path == "/api/token/22" {
			http.Error(w, "fixture revocation unavailable", http.StatusServiceUnavailable)
			return
		}
		writeEnvelope(w, true, nil, "")
	}))
	t.Cleanup(remote.Close)

	db := newSubTestDB(t)
	store, err := NewSubscriptionStoreWithDB(db)
	require.NoError(t, err)
	savedAt := time.Now().UTC()
	require.NoError(t, store.Create(&SubscriptionProfile{
		SubscriptionUID: uid, Provider: "new_api", BaseURL: remote.URL, AccessToken: primary,
		UserID: "10", AuthTokenMode: NewApiAuthModeBearer, Username: "primary", Balance: 120, UsedQuota: 25,
		LastBalanceRefreshAt: &savedAt, LastBalanceRefreshError: "fixture previous error",
		LinkedChannelUIDs: []string{channelUID, "removed-channel"},
		ProvisionedKeys:   []NewApiProvisionedKey{{TokenID: 11, Group: "primary"}},
		Accounts: []NewApiAccount{
			{AccountUID: "secondary", AccessToken: secondary, UserID: "20", AuthTokenMode: NewApiAuthModeBearer,
				ProvisionedKeys: []NewApiProvisionedKey{{TokenID: 22, Group: "secondary"}}},
			{AccountUID: "unrelated", AccessToken: unrelated, UserID: "30", Status: "active", Balance: 51},
		},
	}))
	manager := newProxyTestConfigManager(t, config.UpstreamConfig{
		ChannelUID: channelUID, Name: "fixture", BaseURL: remote.URL, ServiceType: "claude",
		APIKeys: []string{primaryKey, secondaryKey, foreignKey},
		APIKeyConfigs: []config.APIKeyConfig{
			{Key: primaryKey, SourceSubscriptionUID: uid, SourceRemoteTokenID: 11, QuotaGroup: "primary"},
			{Key: secondaryKey, SourceSubscriptionUID: uid, SourceRemoteTokenID: 22, QuotaGroup: "secondary"},
			{Key: foreignKey, SourceSubscriptionUID: "different-subscription", SourceRemoteTokenID: 22, QuotaGroup: "external"},
		},
	})
	manager.CloseWatcher()
	service := NewNewApiSubscriptionSyncService(NewApiSubscriptionSyncServiceDeps{Store: store, CfgManager: manager, QuietLogs: true})
	router := httpbridge.NewApp()
	RegisterSubscriptionAccountRoutes(router.Group("/api"), &NewApiRouteDeps{Store: store, SyncService: service})
	serve := httpbridge.Handler(router)
	remove := func(account string, status int) {
		t.Helper()
		w := httptest.NewRecorder()
		serve.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/subscriptions/"+uid+"/accounts/"+account, nil))
		require.Equal(t, status, w.Code, w.Body.String())
		if status == http.StatusOK {
			require.JSONEq(t, `{"success":true}`, w.Body.String())
		}
	}

	remove("secondary", http.StatusOK)
	remove("secondary", http.StatusNotFound)
	channel := manager.GetConfig().Upstream[0]
	require.Equal(t, []string{primaryKey, foreignKey}, channel.APIKeys)
	require.Len(t, channel.APIKeyConfigs, 2)
	require.Equal(t, primary, store.Get(uid).AccessToken)
	require.Len(t, store.Get(uid).Accounts, 1)

	remove("primary", http.StatusOK)
	remove("primary", http.StatusConflict)
	channel = manager.GetConfig().Upstream[0]
	require.Equal(t, []string{foreignKey}, channel.APIKeys)
	require.Len(t, channel.APIKeyConfigs, 1)
	require.Equal(t, "different-subscription", channel.APIKeyConfigs[0].SourceSubscriptionUID)
	require.Equal(t, "external", channel.APIKeyConfigs[0].QuotaGroup)

	reloaded, err := NewSubscriptionStoreWithDB(db)
	require.NoError(t, err)
	result := reloaded.Get(uid)
	require.NotNil(t, result)
	require.Empty(t, result.AccessToken)
	require.Empty(t, result.UserID)
	require.Empty(t, result.Username)
	require.Empty(t, result.ProvisionedKeys)
	require.Zero(t, result.Balance)
	require.Zero(t, result.UsedQuota)
	require.Nil(t, result.LastBalanceRefreshAt)
	require.Empty(t, result.LastBalanceRefreshError)
	require.Len(t, result.Accounts, 1)
	require.Equal(t, "unrelated", result.Accounts[0].AccountUID)
	require.EqualValues(t, 51, result.Accounts[0].Balance)

	callsMu.Lock()
	observed := append([]upstreamCall(nil), calls...)
	callsMu.Unlock()
	require.Equal(t, []upstreamCall{
		{http.MethodDelete, "/api/token/22", "Bearer " + secondary, "20"},
		{http.MethodDelete, "/api/token/11", "Bearer " + primary, "10"},
	}, observed)
}
