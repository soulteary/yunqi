package autopilot

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestNewAPIAccountRoutesRejectInvalidRequestsWithoutSideEffects(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid account request contacted upstream: %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}))
	t.Cleanup(upstream.Close)
	store, err := NewSubscriptionStoreWithDB(newSubTestDB(t))
	require.NoError(t, err)
	newAccountTestProfile(t, store, upstream.URL)
	require.NoError(t, store.Create(&SubscriptionProfile{SubscriptionUID: "other-provider", Provider: "openai", BaseURL: upstream.URL}))
	handler := httpbridge.Handler(setupSubscriptionAccountRouter(t, &NewApiRouteDeps{Store: store}))
	before := store.Get("sub-acc")
	other := store.Get("other-provider")
	const accounts = "/api/subscriptions/sub-acc/accounts"
	const primary = "/api/subscriptions/sub-acc/newapi-credentials"
	for _, tt := range []struct {
		name, method, path, body string
		status                   int
	}{
		{"add to missing subscription", http.MethodPost, "/api/subscriptions/missing/accounts", `{}`, http.StatusNotFound},
		{"add to other provider", http.MethodPost, "/api/subscriptions/other-provider/accounts", `{}`, http.StatusBadRequest},
		{"add with malformed body", http.MethodPost, accounts, `{`, http.StatusBadRequest},
		{"add with missing token", http.MethodPost, accounts, `{"displayName":"fixture"}`, http.StatusBadRequest},
		{"delete primary from missing subscription", http.MethodDelete, "/api/subscriptions/missing/accounts/primary", "", http.StatusNotFound},
		{"delete primary from other provider", http.MethodDelete, "/api/subscriptions/other-provider/accounts/primary", "", http.StatusBadRequest},
		{"delete from missing subscription", http.MethodDelete, "/api/subscriptions/missing/accounts/acct_sub_1", "", http.StatusNotFound},
		{"refresh missing subscription", http.MethodPost, "/api/subscriptions/missing/accounts/acct_sub_1/refresh", "", http.StatusNotFound},
		{"rotate missing subscription", http.MethodPatch, "/api/subscriptions/missing/accounts/acct_sub_1/credentials", `{}`, http.StatusNotFound},
		{"rotate secondary with malformed body", http.MethodPatch, accounts + "/acct_sub_1/credentials", `{`, http.StatusBadRequest},
		{"rotate missing primary", http.MethodPatch, "/api/subscriptions/missing/newapi-credentials", `{}`, http.StatusNotFound},
		{"rotate other provider primary", http.MethodPatch, "/api/subscriptions/other-provider/newapi-credentials", `{}`, http.StatusBadRequest},
		{"rotate primary with malformed body", http.MethodPatch, primary, `{`, http.StatusBadRequest},
		{"rotate primary with no credentials", http.MethodPatch, primary, `{"proxyPreferDirect":true}`, http.StatusBadRequest},
		{"rotate primary with whitespace token", http.MethodPatch, primary, `{"accessToken":"  "}`, http.StatusBadRequest},
		{"rotate primary with unsupported auth", http.MethodPatch, primary, `{"authTokenMode":"digest"}`, http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			performNewAPIAccountOperation(t, handler, tt.method, tt.path, tt.body, tt.status)
		})
	}
	require.Equal(t, before, store.Get("sub-acc"))
	require.Equal(t, other, store.Get("other-provider"))
}

func TestNewAPIPrimaryCredentialUpdatesRespectVersionsAndPersistNormalizedSettings(t *testing.T) {
	const token = "fixture-rotated-primary-token"
	var checks atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/user/self" || r.Header.Get("Authorization") != token || r.Header.Get("New-API-User") != "42" {
			http.Error(w, "unexpected verification request", http.StatusBadRequest)
			return
		}
		checks.Add(1)
		writeEnvelope(w, true, NewApiUserSelf{ID: 42, Quota: 250, UsedQuota: 5}, "")
	}))
	t.Cleanup(upstream.Close)
	db := newSubTestDB(t)
	store, err := NewSubscriptionStoreWithDB(db)
	require.NoError(t, err)
	newAccountTestProfile(t, store, upstream.URL)
	handler := httpbridge.Handler(setupSubscriptionAccountRouter(t, &NewApiRouteDeps{Store: store}))
	before := store.Get("sub-acc")
	const path = "/api/subscriptions/sub-acc/newapi-credentials"
	body := func(version uint64) string {
		return fmt.Sprintf(`{"accessToken":" %s ","userId":" 42 ","authTokenMode":" RAW ","proxyUrl":"  ","proxyPreferDirect":true,"expectedVersion":%d}`, token, version)
	}
	performNewAPIAccountOperation(t, handler, http.MethodPatch, path, body(before.Version+1), http.StatusConflict)
	require.Equal(t, before, store.Get("sub-acc"))
	res := performNewAPIAccountOperation(t, handler, http.MethodPatch, path, body(before.Version), http.StatusOK)
	require.NotContains(t, res, token)
	require.EqualValues(t, 2, checks.Load())

	reloaded, err := NewSubscriptionStoreWithDB(db)
	require.NoError(t, err)
	persisted := reloaded.Get("sub-acc")
	require.Equal(t, before.Version+1, persisted.Version)
	require.Equal(t, token, persisted.AccessToken)
	require.Equal(t, "42", persisted.UserID)
	require.Equal(t, NewApiAuthModeRaw, persisted.AuthTokenMode)
	require.Empty(t, persisted.ProxyURL)
	require.True(t, persisted.ProxyPreferDirect)
	require.Equal(t, float64(250), persisted.Balance)
	require.EqualValues(t, 5, persisted.UsedQuota)
	require.Equal(t, before.Accounts[0].AccessToken, persisted.Accounts[0].AccessToken)
}

func TestNewAPIAccountPersistenceFailurePreservesExistingCredentialAndBalance(t *testing.T) {
	upstream := mockNewApiSite(t, "", "", true)
	db := newSubTestDB(t)
	store, err := NewSubscriptionStoreWithDB(db)
	require.NoError(t, err)
	newAccountTestProfile(t, store, upstream.URL)
	before := store.Get("sub-acc")
	_, err = db.Exec(`
		CREATE TRIGGER reject_fixture_account_update BEFORE UPDATE ON autopilot_subscriptions
		BEGIN SELECT RAISE(ABORT, 'fixture write rejected'); END;
	`)
	require.NoError(t, err)
	handler := httpbridge.Handler(setupSubscriptionAccountRouter(t, &NewApiRouteDeps{Store: store}))
	const accounts = "/api/subscriptions/sub-acc/accounts"
	for _, tt := range []struct {
		method, path, body string
	}{
		{http.MethodPost, accounts, `{"accessToken":"fixture-add-secret"}`},
		{http.MethodDelete, accounts + "/primary", ""},
		{http.MethodDelete, accounts + "/acct_sub_1", ""},
		{http.MethodPost, accounts + "/acct_sub_1/refresh", ""},
		{http.MethodPatch, accounts + "/acct_sub_1/credentials", `{"accessToken":"fixture-secondary-secret"}`},
		{http.MethodPatch, "/api/subscriptions/sub-acc/newapi-credentials", `{"accessToken":"fixture-primary-secret"}`},
	} {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			body := performNewAPIAccountOperation(t, handler, tt.method, tt.path, tt.body, http.StatusInternalServerError)
			require.Contains(t, body, "fixture write rejected")
			require.Equal(t, before, store.Get("sub-acc"))
		})
	}
	reloaded, err := NewSubscriptionStoreWithDB(db)
	require.NoError(t, err)
	persisted := reloaded.Get("sub-acc")
	require.Equal(t, before.Version, persisted.Version)
	require.Equal(t, before.AccessToken, persisted.AccessToken)
	require.Equal(t, before.Accounts[0].AccessToken, persisted.Accounts[0].AccessToken)
	require.Equal(t, before.Accounts[0].Balance, persisted.Accounts[0].Balance)
}

func performNewAPIAccountOperation(t *testing.T, handler http.Handler, method, path, body string, status int) string {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	require.Equal(t, status, res.Code, "%s %s: %s", method, path, res.Body.String())
	return res.Body.String()
}
