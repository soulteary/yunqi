package autopilot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestNewAPIProvisionReconcilesTokenOwnershipForEachProtocol(t *testing.T) {
	for _, kind := range []string{"messages", "chat", "responses", "gemini", "images", "vectors"} {
		t.Run(kind, func(t *testing.T) {
			const accessToken, apiKey = "fixture-provision-account-secret", "sk-newly-created-key"
			site := mockNewApiSite(t, "", "", true)
			db := newSubTestDB(t)
			store, err := NewSubscriptionStoreWithDB(db)
			require.NoError(t, err)
			manager := setupNewApiTestConfigManager(t)
			sync := NewNewApiSubscriptionSyncService(NewApiSubscriptionSyncServiceDeps{Store: store, CfgManager: manager})
			handler := httpbridge.Handler(setupNewApiRouter(t, &NewApiRouteDeps{Store: store, CfgManager: manager, SyncService: sync}))
			uid := "sub-provision-" + kind
			body, err := json.Marshal(NewApiProvisionRequest{
				SubscriptionUID:            uid,
				DisplayName:                "Protocol fixture",
				BaseURL:                    site.URL,
				AccessToken:                accessToken,
				ChannelKind:                kind,
				ProvisionAllEligibleGroups: true,
			})
			require.NoError(t, err)
			res := requestNewAPIContract(t, handler, http.MethodPost, "/api/subscriptions/newapi/provision", string(body), http.StatusCreated)
			require.NotContains(t, res.Body.String(), accessToken)
			require.NotContains(t, res.Body.String(), apiKey)
			var created NewApiProvisionResponse
			require.NoError(t, json.Unmarshal(res.Body.Bytes(), &created))
			require.NotEmpty(t, created.ChannelUID)
			require.Len(t, created.ProvisionedKeys, 1)
			token := created.ProvisionedKeys[0]
			require.Equal(t, "default", token.Group)

			cfg := manager.GetConfig()
			for _, routeKind := range []string{"messages", "chat", "responses", "gemini", "images", "vectors"} {
				if routeKind != kind {
					require.Empty(t, getChannelSlice(cfg, routeKind), "provisioning %s altered %s", kind, routeKind)
				}
			}
			channels := getChannelSlice(cfg, kind)
			require.Len(t, channels, 1)
			channel := channels[0]
			require.Equal(t, created.ChannelUID, channel.ChannelUID)
			require.Equal(t, []string{apiKey}, channel.APIKeys)
			require.Len(t, channel.APIKeyConfigs, 1)
			key := channel.APIKeyConfigs[0]
			require.Equal(t, uid, key.SourceSubscriptionUID)
			require.Equal(t, int64(token.TokenID), key.SourceRemoteTokenID)
			require.Equal(t, StableKeyUID(uid, int64(token.TokenID)), key.KeyUID)
			require.Equal(t, token.Group, key.QuotaGroup)
			require.Equal(t, newApiSyncStatusFresh, key.MultiplierSyncStatus)

			reloaded, err := NewSubscriptionStoreWithDB(db)
			require.NoError(t, err)
			persisted := reloaded.Get(uid)
			require.NotNil(t, persisted)
			require.Equal(t, []string{created.ChannelUID}, persisted.LinkedChannelUIDs)
			require.Len(t, persisted.ProvisionedKeys, 1)
			require.Equal(t, key.KeyUID, persisted.ProvisionedKeys[0].KeyUID)
		})
	}
}

func TestNewAPIProvisionRejectsInvalidIntentBeforeContactingUpstream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid provision contacted upstream: %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}))
	t.Cleanup(upstream.Close)
	store, err := NewSubscriptionStoreWithDB(newSubTestDB(t))
	require.NoError(t, err)
	manager := newProxyTestConfigManager(t, config.UpstreamConfig{
		ChannelUID: "ch-existing-name", ServiceType: "claude", BaseURL: "https://different.invalid",
		APIKeys: []string{"fixture-manual-key"},
	})
	existing := manager.GetConfig().Upstream[0]
	handler := httpbridge.Handler(setupNewApiRouter(t, &NewApiRouteDeps{Store: store, CfgManager: manager}))
	valid := NewApiProvisionRequest{
		SubscriptionUID: "sub-provision-rejected", DisplayName: "Rejected fixture", BaseURL: upstream.URL,
		AccessToken: "fixture-never-sent", ChannelKind: "messages",
	}
	t.Run("malformed body", func(t *testing.T) {
		requestNewAPIContract(t, handler, http.MethodPost, "/api/subscriptions/newapi/provision", `{`, http.StatusBadRequest)
	})
	for _, tt := range []struct {
		name   string
		edit   func(*NewApiProvisionRequest)
		status int
	}{
		{"missing display name", func(req *NewApiProvisionRequest) { req.DisplayName = "" }, http.StatusBadRequest},
		{"fixed name with all groups", func(req *NewApiProvisionRequest) {
			req.ProvisionAllEligibleGroups = true
			req.ProvisionKeyName = "fixed-name"
		}, http.StatusUnprocessableEntity},
		{"channel name collision", func(req *NewApiProvisionRequest) { req.ChannelName = existing.Name }, http.StatusConflict},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := valid
			tt.edit(&req)
			body, err := json.Marshal(req)
			require.NoError(t, err)
			requestNewAPIContract(t, handler, http.MethodPost, "/api/subscriptions/newapi/provision", string(body), tt.status)
		})
	}
	require.Empty(t, store.ListAll())
	require.Equal(t, []config.UpstreamConfig{existing}, manager.GetConfig().Upstream)
}

func requestNewAPIContract(t *testing.T, handler http.Handler, method, path, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	require.Equal(t, want, res.Code, "%s %s: %s", method, path, res.Body.String())
	return res
}
