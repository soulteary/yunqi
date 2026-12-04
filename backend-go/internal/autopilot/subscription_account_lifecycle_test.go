package autopilot

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestNewAPISubscriptionAccountCredentialsAndBalanceLifecycle(t *testing.T) {
	const primaryToken, oldToken, newToken = "fixture-primary-token", "fixture-secondary-old", "fixture-secondary-new"
	var failRefresh atomic.Bool
	var oldChecks, newChecks atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/user/self" {
			http.NotFound(w, r)
			return
		}
		switch r.Header.Get("Authorization") {
		case "Bearer " + oldToken:
			oldChecks.Add(1)
			if failRefresh.Load() {
				http.Error(w, "temporary upstream error", http.StatusServiceUnavailable)
				return
			}
			writeEnvelope(w, true, NewApiUserSelf{ID: 21, Username: "reader", Quota: 125}, "")
		case "Bearer " + newToken:
			newChecks.Add(1)
			writeEnvelope(w, true, NewApiUserSelf{ID: 42, Username: "reader", Quota: 250}, "")
		default:
			http.Error(w, "invalid credential", http.StatusUnauthorized)
		}
	}))
	t.Cleanup(upstream.Close)

	db := newSubTestDB(t)
	store, err := NewSubscriptionStoreWithDB(db)
	require.NoError(t, err)
	profile := newTestSubscription("sub-lifecycle", "Lifecycle fixture")
	profile.Provider = "new_api"
	profile.BaseURL = upstream.URL
	profile.AccessToken = primaryToken
	profile.UserID = "14"
	profile.Accounts = []NewApiAccount{
		{AccountUID: "account-one", DisplayName: "Reader", UserID: "21", AccessToken: oldToken, AuthTokenMode: NewApiAuthModeBearer},
		{AccountUID: "account-two", DisplayName: "Other", UserID: "7", AccessToken: "fixture-other", Balance: 10},
	}
	require.NoError(t, store.Create(profile))
	router := httpbridge.NewApp()
	RegisterSubscriptionAccountRoutes(router.Group("/api"), &NewApiRouteDeps{Store: store})
	handler := httpbridge.Handler(router)
	const accounts = "/api/subscriptions/sub-lifecycle/accounts"
	request := func(method, path, body string, status int) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		require.Equal(t, status, res.Code, "%s %s: %s", method, path, res.Body.String())
		for _, token := range []string{primaryToken, oldToken, newToken} {
			require.NotContains(t, res.Body.String(), token)
		}
		return res
	}

	res := request(http.MethodGet, accounts, "", http.StatusOK)
	var listed NewApiAccountListResponse
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &listed))
	require.Len(t, listed.Accounts, 2)
	require.Equal(t, "Reader", listed.Accounts[0].DisplayName)
	require.NotEmpty(t, listed.Accounts[0].AccessTokenMasked)
	request(http.MethodGet, "/api/subscriptions/missing/accounts", "", http.StatusNotFound)

	refresh := accounts + "/account-one/refresh"
	credentials := accounts + "/account-one/credentials"
	res = request(http.MethodPost, refresh, "", http.StatusOK)
	var item NewApiAccountItem
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &item))
	require.Equal(t, float64(125), item.Balance)
	require.Equal(t, "active", item.Status)
	require.False(t, item.LastCheckedAt.IsZero())

	failRefresh.Store(true)
	request(http.MethodPost, refresh, "", http.StatusBadGateway)
	failed := store.Get(profile.SubscriptionUID).Accounts[0]
	require.Equal(t, "error", failed.Status)
	require.Equal(t, float64(125), failed.Balance)
	require.EqualValues(t, 2, oldChecks.Load())

	request(http.MethodPatch, credentials, `{}`, http.StatusBadRequest)
	request(http.MethodPatch, credentials, `{"accessToken":"fixture-rejected"}`, http.StatusBadGateway)
	require.Equal(t, oldToken, store.Get(profile.SubscriptionUID).Accounts[0].AccessToken)
	res = request(http.MethodPatch, credentials, fmt.Sprintf(`{"accessToken":%q,"userId":""}`, newToken), http.StatusOK)
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &item))
	require.Equal(t, "42", item.UserID)
	require.Equal(t, "active", item.Status)
	require.Equal(t, float64(250), item.Balance)
	require.EqualValues(t, 1, newChecks.Load())

	updated := store.Get(profile.SubscriptionUID)
	require.Equal(t, primaryToken, updated.AccessToken)
	require.Equal(t, newToken, updated.Accounts[0].AccessToken)
	require.Equal(t, float64(10), updated.Accounts[1].Balance)
	request(http.MethodDelete, accounts+"/account-one", "", http.StatusOK)
	request(http.MethodDelete, accounts+"/account-one", "", http.StatusNotFound)
	request(http.MethodDelete, accounts+"/primary", "", http.StatusOK)
	request(http.MethodDelete, accounts+"/primary", "", http.StatusConflict)

	reloaded, err := NewSubscriptionStoreWithDB(db)
	require.NoError(t, err)
	remaining := reloaded.Get(profile.SubscriptionUID)
	require.NotNil(t, remaining)
	require.Equal(t, upstream.URL, remaining.BaseURL)
	require.Empty(t, remaining.AccessToken)
	require.Empty(t, remaining.UserID)
	require.Len(t, remaining.Accounts, 1)
	require.Equal(t, "account-two", remaining.Accounts[0].AccountUID)
	require.Equal(t, float64(10), remaining.Accounts[0].Balance)
}
