package autopilot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestAddSubscriptionAccountRollsBackOnlyNewlyCreatedKeys(t *testing.T) {
	const accountAccess = "fixture-new-account-access"
	var mu sync.Mutex
	var createdGroups, removedPaths []string
	existing := NewApiToken{ID: 7, Name: "ccx-a-reused", Group: "a-reused", Key: "sk-fixture-reused-key", Status: 1}
	var pending *NewApiToken
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/user/self", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+accountAccess {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeEnvelope(w, true, NewApiUserSelf{ID: 42, Username: "fixture-account", Quota: 15}, "")
	})
	mux.HandleFunc("GET /api/user/self/groups", func(w http.ResponseWriter, _ *http.Request) {
		writeEnvelope(w, true, map[string]NewApiGroupInfo{
			"a-reused": {Ratio: 0.5}, "b-created": {Ratio: 0.75}, "c-refused": {Ratio: 1},
		}, "")
	})
	mux.HandleFunc("GET /api/user/models", func(w http.ResponseWriter, _ *http.Request) {
		writeEnvelope(w, true, []string{"fixture-model"}, "")
	})
	mux.HandleFunc("GET /api/token/", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		items := []NewApiToken{existing}
		if pending != nil {
			items = append(items, *pending)
		}
		writeEnvelope(w, true, newApiTokenListData{Items: items}, "")
	})
	mux.HandleFunc("POST /api/token/", func(w http.ResponseWriter, r *http.Request) {
		var req NewApiCreateTokenRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		createdGroups = append(createdGroups, req.Group)
		if req.Group == "c-refused" {
			http.Error(w, "temporary provisioning error", http.StatusServiceUnavailable)
			return
		}
		pending = &NewApiToken{ID: 91, Name: req.Name, Group: req.Group, Key: "sk-fixture-created-key", Status: 1}
		writeEnvelope(w, true, *pending, "")
	})
	mux.HandleFunc("DELETE /api/token/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		removedPaths = append(removedPaths, r.URL.Path)
		if r.URL.Path != "/api/token/91" || pending == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		pending = nil
		writeEnvelope(w, true, nil, "")
	})
	upstream := httptest.NewServer(mux)
	t.Cleanup(upstream.Close)

	store, err := NewSubscriptionStoreWithDB(newSubTestDB(t))
	require.NoError(t, err)
	newAccountTestProfile(t, store, upstream.URL)
	before := store.Get("sub-acc")
	cfgManager := setupNewApiTestConfigManager(t)
	router := setupSubscriptionAccountRouter(t, &NewApiRouteDeps{Store: store, CfgManager: cfgManager})
	req := httptest.NewRequest(http.MethodPost, "/api/subscriptions/sub-acc/accounts",
		strings.NewReader(`{"accessToken":"fixture-new-account-access","authTokenMode":"bearer","provisionAllEligibleGroups":true}`))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	httpbridge.Handler(router).ServeHTTP(res, req)
	require.Equal(t, http.StatusBadGateway, res.Code, res.Body.String())
	require.Contains(t, res.Body.String(), "c-refused")
	require.NotContains(t, res.Body.String(), accountAccess)
	require.Equal(t, before, store.Get("sub-acc"))
	require.Empty(t, cfgManager.GetConfig().Upstream)

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{"b-created", "c-refused"}, createdGroups)
	require.Equal(t, []string{"/api/token/91"}, removedPaths)
	require.Nil(t, pending)
}
