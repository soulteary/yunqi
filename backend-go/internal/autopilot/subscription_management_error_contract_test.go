package autopilot

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestSubscriptionManagementKeepsProfilesIntactWhenWritesFail(t *testing.T) {
	store, router := setupSubRouter(t)
	const uid = "fixture-subscription"
	require.NoError(t, store.Create(&SubscriptionProfile{
		SubscriptionUID: uid, DisplayName: "Original", LinkedChannelUIDs: []string{"fixture-linked"},
	}))
	before := store.Get(uid)
	for _, event := range []string{"INSERT", "UPDATE", "DELETE"} {
		_, err := store.db.ExecContext(t.Context(), "CREATE TRIGGER fixture_block_"+event+
			" BEFORE "+event+" ON autopilot_subscriptions BEGIN SELECT RAISE(ABORT, 'fixture subscription write failed'); END")
		require.NoError(t, err)
	}
	const resource = "/subscriptions/" + uid
	for _, test := range []struct{ method, target, body string }{
		{http.MethodPost, "/subscriptions", `{"subscriptionUid":"fixture-new","displayName":"New"}`},
		{http.MethodPut, resource, `{"displayName":"Pending write"}`},
		{http.MethodPost, resource + "/link", `{"channelUid":"fixture-other"}`},
		{http.MethodPost, resource + "/unlink", `{"channelUid":"fixture-linked"}`},
		{http.MethodDelete, resource, ""},
	} {
		response := performRequest(router, test.method, test.target, test.body)
		require.Equalf(t, http.StatusInternalServerError, response.Code, "%s %s: %s", test.method, test.target, response.Body)
		require.Contains(t, response.Body.String(), "fixture subscription write failed")
	}
	require.Equal(t, before, store.Get(uid))
	require.Nil(t, store.Get("fixture-new"))
}

func TestSubscriptionRefreshRejectsUnsupportedAndUnconfiguredProviders(t *testing.T) {
	store, router := setupSubRouter(t)
	for _, test := range []struct {
		profile *SubscriptionProfile
		status  int
		message string
	}{
		{&SubscriptionProfile{SubscriptionUID: "fixture-missing-key", Provider: "openai"}, http.StatusBadRequest, "未配置 BillingAPIKey"},
		{&SubscriptionProfile{SubscriptionUID: "fixture-unsupported", Provider: "fixture-provider", BillingAPIKey: "fixture-billing"}, http.StatusBadRequest, "不支持自动余额刷新"},
		{&SubscriptionProfile{SubscriptionUID: "fixture-no-worker", Provider: "openai", BillingAPIKey: "fixture-billing"}, http.StatusInternalServerError, "余额刷新服务未就绪"},
		{&SubscriptionProfile{SubscriptionUID: "fixture-no-syncer", Provider: "new_api"}, http.StatusInternalServerError, "new-api 同步服务未就绪"},
	} {
		require.NoError(t, store.Create(test.profile))
		initial := store.Get(test.profile.SubscriptionUID)
		response := performRequest(router, http.MethodPost, "/subscriptions/"+test.profile.SubscriptionUID+"/refresh", "")
		require.Equalf(t, test.status, response.Code, "refresh %s: %s", test.profile.SubscriptionUID, response.Body)
		require.Contains(t, response.Body.String(), test.message)
		require.Equal(t, initial, store.Get(test.profile.SubscriptionUID))
	}
	missing := performRequest(router, http.MethodPost, "/subscriptions/fixture-missing/refresh", "")
	require.Equal(t, http.StatusNotFound, missing.Code)
}

func TestSubscriptionNewAPIRefreshIncludesFailedSyncResult(t *testing.T) {
	store, _ := setupSubRouter(t)
	const uid = "fixture-new-api-sync-error"
	require.NoError(t, store.Create(&SubscriptionProfile{SubscriptionUID: uid, Provider: "new_api", Balance: 32}))
	service := NewNewApiSubscriptionSyncService(NewApiSubscriptionSyncServiceDeps{Store: store})
	router := httpbridge.NewApp()
	RegisterSubscriptionRoutes(router, store, nil, service)
	response := performRequest(router, http.MethodPost, "/subscriptions/"+uid+"/refresh", "")
	require.Equalf(t, http.StatusBadGateway, response.Code, "%s", response.Body)
	require.Contains(t, response.Body.String(), "refreshResult")
	require.EqualValues(t, 32, store.Get(uid).Balance)
}

func TestSubscriptionNewAPIRefreshReportsSavedBalanceAndMaskedToken(t *testing.T) {
	store, _ := setupSubRouter(t)
	const uid, token = "fixture-new-api-sync", "fixture-access-token-4321"
	require.NoError(t, store.Create(&SubscriptionProfile{
		SubscriptionUID: uid, Provider: "new_api", BaseURL: "https://fixture-newapi.invalid", AccessToken: token, Balance: 32,
	}))
	adapter := &catchUpFakeAdapter{models: []string{"fixture-model"}, groups: map[string]float64{"fixture-group": 1.25}}
	service := NewNewApiSubscriptionSyncService(NewApiSubscriptionSyncServiceDeps{Store: store, Adapter: adapter})
	router := httpbridge.NewApp()
	RegisterSubscriptionRoutes(router, store, nil, service)
	response := performRequest(router, http.MethodPost, "/subscriptions/"+uid+"/refresh", "")
	require.Equalf(t, http.StatusOK, response.Code, "%s", response.Body)
	require.NotContains(t, response.Body.String(), token)
	var body struct {
		Subscription SubscriptionItem `json:"subscription"`
		Refresh      NewApiSyncResult `json:"refreshResult"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	require.Equal(t, "****4321", body.Subscription.AccessTokenMasked)
	require.EqualValues(t, 100, body.Subscription.Balance)
	require.Equal(t, []string{"fixture-model"}, body.Subscription.AvailableModels)
	require.True(t, body.Refresh.Success)
	require.EqualValues(t, 100, store.Get(uid).Balance)
}

func TestSubscriptionManagementRejectsMalformedCreateAndUnlinkRequests(t *testing.T) {
	store, router := setupSubRouter(t)
	const uid = "fixture-subscription-malformed"
	require.NoError(t, store.Create(&SubscriptionProfile{SubscriptionUID: uid, LinkedChannelUIDs: []string{"fixture-linked"}}))
	created := performRequest(router, http.MethodPost, "/subscriptions", `{"balance":"malformed"}`)
	require.Equal(t, http.StatusBadRequest, created.Code)
	unlinked := performRequest(router, http.MethodPost, "/subscriptions/"+uid+"/unlink", `{"channelUid":false}`)
	require.Equal(t, http.StatusBadRequest, unlinked.Code)
	require.Equal(t, []string{"fixture-linked"}, store.Get(uid).LinkedChannelUIDs)
	require.Len(t, store.ListAll(), 1)
}
