package autopilot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestNewAPISubscriptionAddAccountReconcilesRouteOwnership(t *testing.T) {
	for _, scenario := range []struct {
		name             string
		existingRouteKey string
		status           int
	}{
		{"new key appended", "sk-other-subscription-key", http.StatusCreated},
		{"foreign key preserved", "sk-created-account-key", http.StatusConflict},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			const accessToken = "fixture-new-account-secret"
			site, created, deleted := newAccountOwnershipTestSite(t, accessToken)
			store, err := NewSubscriptionStoreWithDB(newSubTestDB(t))
			require.NoError(t, err)
			newAccountTestProfile(t, store, site.URL)
			require.NoError(t, store.LinkChannel("sub-acc", "ch-no-longer-present"))
			require.NoError(t, store.LinkChannel("sub-acc", "ch-account-fixture"))
			owner := config.APIKeyConfig{Key: scenario.existingRouteKey, SourceSubscriptionUID: "sub-foreign", SourceRemoteTokenID: 9}
			manager := newProxyTestConfigManager(t, healChannel("ch-account-fixture", []string{owner.Key}, []config.APIKeyConfig{owner}))
			before := store.Get("sub-acc")
			beforeChannel := manager.GetConfig().Upstream[0]
			svc := NewNewApiSubscriptionSyncService(NewApiSubscriptionSyncServiceDeps{Store: store, CfgManager: manager})
			handler := httpbridge.Handler(setupSubscriptionAccountRouter(t, &NewApiRouteDeps{Store: store, CfgManager: manager, SyncService: svc}))
			const path = "/api/subscriptions/sub-acc/accounts"
			res := requestNewAPIContract(t, handler, http.MethodPost, path,
				`{"accessToken":"`+accessToken+`","displayName":"New account","provisionAllEligibleGroups":true}`, scenario.status)
			require.NotContains(t, res.Body.String(), accessToken)
			require.NotContains(t, res.Body.String(), "sk-created-account-key")
			require.EqualValues(t, 1, created.Load())
			after := store.Get("sub-acc")
			channel := manager.GetConfig().Upstream[0]
			if scenario.status == http.StatusConflict {
				require.EqualValues(t, 1, deleted.Load())
				require.Equal(t, before.Accounts, after.Accounts)
				require.Equal(t, beforeChannel, channel)
				return
			}

			require.Zero(t, deleted.Load())
			var added NewApiAccountItem
			require.NoError(t, json.Unmarshal(res.Body.Bytes(), &added))
			require.NotEmpty(t, added.AccessTokenMasked)
			require.Len(t, after.Accounts, 2)
			require.Equal(t, before.Accounts[0], after.Accounts[0])
			persisted := after.Accounts[1]
			require.Equal(t, added.AccountUID, persisted.AccountUID)
			require.Equal(t, "42", persisted.UserID)
			require.Len(t, persisted.ProvisionedKeys, 1)
			keyUID := StableKeyUID("sub-acc", 51)
			require.Equal(t, keyUID, persisted.ProvisionedKeys[0].KeyUID)
			require.ElementsMatch(t, []string{owner.Key, "sk-created-account-key"}, channel.APIKeys)
			require.Len(t, channel.APIKeyConfigs, 2)
			require.Equal(t, beforeChannel.APIKeyConfigs[0], channel.APIKeyConfigs[0])
			binding := channel.APIKeyConfigs[1]
			require.Equal(t, keyUID, binding.KeyUID)
			require.Equal(t, "sub-acc", binding.SourceSubscriptionUID)
			require.EqualValues(t, 51, binding.SourceRemoteTokenID)
			require.Equal(t, "default", binding.QuotaGroup)
		})
	}
}

func newAccountOwnershipTestSite(t *testing.T, accessToken string) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var created, deleted atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/user/self", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+accessToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeEnvelope(w, true, NewApiUserSelf{ID: 42, Quota: 125}, "")
	})
	mux.HandleFunc("GET /api/user/self/groups", func(w http.ResponseWriter, _ *http.Request) {
		writeEnvelope(w, true, map[string]NewApiGroupInfo{"default": {Ratio: 1}}, "")
	})
	mux.HandleFunc("GET /api/user/models", func(w http.ResponseWriter, _ *http.Request) {
		writeEnvelope(w, true, []string{"fixture-model"}, "")
	})
	mux.HandleFunc("GET /api/token/", func(w http.ResponseWriter, _ *http.Request) {
		writeEnvelope(w, true, newApiTokenListData{Items: []NewApiToken{}}, "")
	})
	mux.HandleFunc("POST /api/token/", func(w http.ResponseWriter, r *http.Request) {
		var req NewApiCreateTokenRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Group != "default" {
			http.Error(w, "invalid fixture group", http.StatusBadRequest)
			return
		}
		created.Add(1)
		writeEnvelope(w, true, NewApiToken{ID: 51, Name: req.Name, Group: req.Group, Key: "sk-created-account-key", Status: 1}, "")
	})
	mux.HandleFunc("DELETE /api/token/51", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+accessToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		deleted.Add(1)
		writeEnvelope(w, true, nil, "")
	})
	site := httptest.NewServer(mux)
	t.Cleanup(site.Close)
	return site, &created, &deleted
}
