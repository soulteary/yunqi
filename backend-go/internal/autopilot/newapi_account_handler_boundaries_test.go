package autopilot

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestAddNewAPIAccountRequiresVerifiedCredentialsAndEligibleGroups(t *testing.T) {
	const token = "fixture-new-account-token"
	for _, test := range []struct {
		name         string
		verify, list bool
		status       int
		detail       string
	}{
		{"credentials rejected", false, false, http.StatusBadGateway, "账号验证失败"},
		{"groups unavailable", true, false, http.StatusBadGateway, "无法获取该账号分组倍率"},
		{"groups exceed channel limit", true, true, http.StatusUnprocessableEntity, "分组倍率校验失败"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var groupCalls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/user/self":
					if !test.verify {
						http.Error(w, "fixture credential rejected", http.StatusUnauthorized)
						return
					}
					writeEnvelope(w, true, NewApiUserSelf{ID: 42, Quota: 500}, "")
				case "/api/user/self/groups":
					groupCalls.Add(1)
					if !test.list {
						http.Error(w, "fixture catalog unavailable", http.StatusServiceUnavailable)
						return
					}
					writeEnvelope(w, true, map[string]NewApiGroupInfo{"default": {Ratio: 99}}, "")
				default:
					t.Errorf("unexpected provider request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(upstream.Close)
			store := newTestSubscriptionStore(t)
			newAccountTestProfile(t, store, upstream.URL)
			before := store.Get("sub-acc")
			manager := setupNewApiTestConfigManager(t)
			handler := httpbridge.Handler(setupSubscriptionAccountRouter(t, &NewApiRouteDeps{Store: store, CfgManager: manager}))
			const request = `{"accessToken":"` + token + `","userId":"42","maxGroupMultiplier":1,"provisionAllEligibleGroups":true}`
			response := performNewAPIAccountOperation(t, handler, http.MethodPost, "/api/subscriptions/sub-acc/accounts", request, test.status)
			require.Contains(t, response, test.detail)
			require.NotContains(t, response, token)
			require.Equal(t, before, store.Get("sub-acc"))
			require.Empty(t, manager.GetConfig().Upstream)
			if test.verify {
				require.Positive(t, groupCalls.Load())
			} else {
				require.Zero(t, groupCalls.Load())
			}
		})
	}
}

func TestNewAPIAccountCredentialRotationDoesNotRestoreRemovedAccount(t *testing.T) {
	const uid, removed = "sub-acc", "acct_sub_1"
	const replacement = "fixture-replacement-account-token"
	store := newTestSubscriptionStore(t)
	var checks atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/user/self" || r.Header.Get("Authorization") != "Bearer "+replacement {
			t.Errorf("unexpected account verification %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		checks.Add(1)
		if err := store.RemoveAccount(uid, removed); err != nil {
			t.Error(err)
			http.Error(w, "fixture account removal failed", http.StatusInternalServerError)
			return
		}
		writeEnvelope(w, true, NewApiUserSelf{ID: 42, Quota: 300}, "")
	}))
	t.Cleanup(upstream.Close)
	newAccountTestProfile(t, store, upstream.URL)
	require.NoError(t, store.Patch(uid, nil, func(profile *SubscriptionProfile) error {
		profile.Accounts[0].AuthTokenMode = ""
		return nil
	}))
	require.NoError(t, store.AddAccount(uid, NewApiAccount{AccountUID: "fixture-retained", AccessToken: "fixture-retained-token", Balance: 17}))
	before := store.Get(uid)
	handler := httpbridge.Handler(setupSubscriptionAccountRouter(t, &NewApiRouteDeps{Store: store}))
	response := performNewAPIAccountOperation(t, handler, http.MethodPatch, "/api/subscriptions/sub-acc/accounts/acct_sub_1/credentials", `{"accessToken":"`+replacement+`"}`, http.StatusNotFound)
	require.Contains(t, response, removed)
	require.NotContains(t, response, replacement)
	require.EqualValues(t, 1, checks.Load())
	after := store.Get(uid)
	require.Equal(t, before.AccessToken, after.AccessToken)
	require.Equal(t, before.Accounts[1:], after.Accounts)
}
