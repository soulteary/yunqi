package autopilot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
)

const (
	credentialRemovalAccount = "acct_remove_fixture"
	credentialRemovalOld     = "cred_fixture_old"
	credentialRemovalRemain  = "cred_fixture_remain"
	credentialRemovalOldKey  = "fixture-old-key"
	credentialRemovalKeepKey = "fixture-keep-key"
)

func TestDeleteManagedCredentialUpdatesEveryRouteAndRetainsTheLastKey(t *testing.T) {
	manager := newManagedCredentialRemovalFixture(t)
	db := newTestDB(t)
	store, err := NewProfileStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	channels := manager.GetAccountChannels(credentialRemovalAccount)
	if len(channels) != 2 {
		t.Fatalf("fixture has %d managed channels, want two", len(channels))
	}
	runner := NewAutoDiscoveryRunner(store, nil)
	for _, channel := range channels {
		uid := channel.Upstream.ChannelUID
		runner.tasks[uid] = &DiscoveryTask{ChannelUID: uid, Status: DiscoveryStatusRunning}
	}

	removed := newTestProfile("profile-to-remove", channels[0].Upstream.ChannelUID, channels[0].Kind, channels[0].Upstream.BaseURL)
	removed.AccountUID, removed.CredentialUID = credentialRemovalAccount, credentialRemovalOld
	legacy := newTestProfile("legacy-profile-to-remove", channels[1].Upstream.ChannelUID, channels[1].Kind, channels[1].Upstream.BaseURL)
	legacy.AccountUID, legacy.CredentialUID, legacy.KeyHash = credentialRemovalAccount, "", KeyHashFromAPIKey(credentialRemovalOldKey)
	retained := newTestProfile("retained-profile", channels[0].Upstream.ChannelUID, channels[0].Kind, channels[0].Upstream.BaseURL)
	retained.AccountUID, retained.CredentialUID = credentialRemovalAccount, credentialRemovalRemain
	for _, profile := range []*KeyEndpointProfile{removed, legacy, retained} {
		if err := store.Upsert(profile); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}

	router := setupAutoManagedRouter(&AutoManagedDeps{CfgManager: manager, Runner: runner})
	handler := httpbridge.Handler(router)
	deleteManagedCredentialFixture(t, handler, "missing", credentialRemovalOld, http.StatusNotFound)
	deleteManagedCredentialFixture(t, handler, credentialRemovalAccount, "missing", http.StatusNotFound)
	body := deleteManagedCredentialFixture(t, handler, credentialRemovalAccount, credentialRemovalOld, http.StatusOK)
	var summary updateAccountResponse
	if err := json.Unmarshal(body, &summary); err != nil {
		t.Fatal(err)
	}
	if summary.KeyCount != 1 || summary.ChannelCount != 2 || summary.DiscoveryStarted != 0 {
		t.Errorf("credential deletion response = %+v", summary)
	}
	deleteManagedCredentialFixture(t, handler, credentialRemovalAccount, credentialRemovalRemain, http.StatusConflict)
	assertRemainingManagedCredential(t, manager)

	reloaded, err := NewProfileStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Get(removed.EndpointUID) != nil || reloaded.Get(legacy.EndpointUID) != nil || reloaded.Get(retained.EndpointUID) == nil {
		t.Errorf("reloaded endpoint profiles do not match deletion outcome: %+v", reloaded.ListAll())
	}
}

func newManagedCredentialRemovalFixture(t *testing.T) *config.ConfigManager {
	t.Helper()
	const baseURL = "https://fixture.example.com"
	channel := config.UpstreamConfig{
		AccountUID: credentialRemovalAccount, Name: "fixture-messages", ChannelUID: "fixture-config-messages",
		ServiceType: "claude", BaseURL: baseURL, AutoManaged: true,
		APIKeys: []string{credentialRemovalOldKey, credentialRemovalKeepKey},
		APIKeyConfigs: []config.APIKeyConfig{
			{Key: credentialRemovalOldKey, CredentialUID: credentialRemovalOld, BaseURL: baseURL},
			{Key: credentialRemovalKeepKey, CredentialUID: credentialRemovalRemain, BaseURL: baseURL},
		},
	}
	responses := channel
	responses.Name, responses.ChannelUID, responses.ServiceType = "fixture-responses", "fixture-config-responses", "openai"
	manager, cleanup := createTestConfigManager(t, config.Config{
		Upstream: []config.UpstreamConfig{channel}, ResponsesUpstream: []config.UpstreamConfig{responses},
		ManagedAccounts: []config.ManagedAccountConfig{{
			AccountUID: credentialRemovalAccount, Name: "fixture",
			Credentials: []config.ManagedAccountCredential{
				{CredentialUID: credentialRemovalOld, APIKey: credentialRemovalOldKey},
				{CredentialUID: credentialRemovalRemain, APIKey: credentialRemovalKeepKey},
			},
		}},
	})
	t.Cleanup(cleanup)
	return manager
}

func deleteManagedCredentialFixture(t *testing.T, handler http.Handler, accountUID, credentialUID string, wantStatus int) []byte {
	t.Helper()
	response := httptest.NewRecorder()
	path := "/api/accounts/" + accountUID + "/credentials/" + credentialUID
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodDelete, path, nil))
	if response.Code != wantStatus {
		t.Fatalf("DELETE %s = %d, want %d, body=%s", path, response.Code, wantStatus, response.Body)
	}
	return response.Body.Bytes()
}

func assertRemainingManagedCredential(t *testing.T, manager *config.ConfigManager) {
	t.Helper()
	channels := manager.GetAccountChannels(credentialRemovalAccount)
	if len(channels) != 2 {
		t.Fatalf("remaining account routes = %d, want two", len(channels))
	}
	for _, channel := range channels {
		if !slices.Equal(channel.Upstream.APIKeys, []string{credentialRemovalKeepKey}) {
			t.Errorf("%s key list differs from the single retained key", channel.Upstream.ChannelUID)
		}
		configs := channel.Upstream.APIKeyConfigs
		if len(configs) != 1 || configs[0].CredentialUID != credentialRemovalRemain {
			t.Errorf("%s does not retain the original credential ID", channel.Upstream.ChannelUID)
		}
	}
}
