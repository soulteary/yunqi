package autopilot

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/require"
)

func TestManagedCredentialAddRejectsAuthenticationFailureBeforeChangingAnyRoute(t *testing.T) {
	cfg := newManagedCredentialRemovalFixture(t)
	cfg.CloseWatcher()
	const candidate = "fixture-add-rejected-key"
	var verified []string
	router := setupAutoManagedRouter(&AutoManagedDeps{
		CfgManager: cfg,
		VerifyChannelKey: func(_ context.Context, kind string, _ config.UpstreamConfig, key string) error {
			verified = append(verified, kind+"/"+key)
			if kind == "responses" {
				return &KeyVerifyError{MaskedKey: "fixture-***", AuthFailed: true, Probe: "local fixture", Diagnostics: []string{"HTTP 401"}}
			}
			return nil
		},
	})
	path := "/api/accounts/" + credentialRemovalAccount + "/credentials"
	response := performJSONRequest(t, router, http.MethodPost, path, map[string][]string{"apiKeys": {candidate}})
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	var failure struct {
		VerifyFailure bool `json:"verifyFailure"`
		AuthFailed    bool `json:"authFailed"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &failure))
	require.True(t, failure.VerifyFailure)
	require.True(t, failure.AuthFailed)
	require.NotContains(t, response.Body.String(), candidate)
	require.Contains(t, verified, "responses/"+candidate)
	channels := cfg.GetAccountChannels(credentialRemovalAccount)
	require.Len(t, channels, 2)
	for _, channel := range channels {
		require.ElementsMatch(t, []string{credentialRemovalOldKey, credentialRemovalKeepKey}, channel.Upstream.APIKeys)
	}
}

func TestManagedCredentialAddKeepsExistingIdentityAndReportsOnlyNewKeys(t *testing.T) {
	cfg := newManagedCredentialRemovalFixture(t)
	cfg.CloseWatcher()
	const candidate = "fixture-add-valid-key"
	var verified, reset []string
	router := setupAutoManagedRouter(&AutoManagedDeps{
		CfgManager: cfg,
		VerifyChannelKey: func(_ context.Context, kind string, _ config.UpstreamConfig, key string) error {
			verified = append(verified, kind+"/"+key)
			return nil
		},
		ResetChannelMetrics: func(kind string, _ int) { reset = append(reset, kind) },
	})
	path := "/api/accounts/" + credentialRemovalAccount + "/credentials"
	badBody := performRawRequest(router, http.MethodPost, path, []byte(`{`))
	require.Equal(t, http.StatusBadRequest, badBody.Code, badBody.Body.String())
	missing := performJSONRequest(t, router, http.MethodPost, "/api/accounts/missing/credentials", map[string][]string{"apiKeys": {candidate}})
	require.Equal(t, http.StatusNotFound, missing.Code, missing.Body.String())
	unavailable := performJSONRequest(t, setupAutoManagedRouter(nil), http.MethodPost, path, map[string][]string{"apiKeys": {candidate}})
	require.Equal(t, http.StatusServiceUnavailable, unavailable.Code, unavailable.Body.String())
	require.Empty(t, verified)

	result := performJSONRequest(t, router, http.MethodPost, path, map[string][]string{"apiKeys": {candidate, credentialRemovalKeepKey, candidate, " "}})
	require.Equal(t, http.StatusCreated, result.Code, result.Body.String())
	var summary updateAccountResponse
	require.NoError(t, json.Unmarshal(result.Body.Bytes(), &summary))
	require.Equal(t, credentialRemovalAccount, summary.AccountUID)
	require.Equal(t, 3, summary.KeyCount)
	require.Equal(t, 2, summary.ChannelCount)
	require.NotContains(t, result.Body.String(), candidate)
	require.ElementsMatch(t, []string{"messages/" + candidate, "responses/" + candidate}, verified)
	require.ElementsMatch(t, []string{"messages", "responses"}, reset)
	for _, channel := range cfg.GetAccountChannels(credentialRemovalAccount) {
		index := slices.IndexFunc(channel.Upstream.APIKeyConfigs, func(key config.APIKeyConfig) bool { return key.Key == candidate })
		require.NotEqual(t, -1, index)
		require.Equal(t, config.GenerateCredentialUID(credentialRemovalAccount, candidate), channel.Upstream.APIKeyConfigs[index].CredentialUID)
	}
	for _, channel := range cfg.GetAccountChannels(credentialRemovalAccount) {
		index := slices.IndexFunc(channel.Upstream.APIKeyConfigs, func(key config.APIKeyConfig) bool { return key.Key == credentialRemovalKeepKey })
		require.NotEqual(t, -1, index)
		require.Equal(t, credentialRemovalRemain, channel.Upstream.APIKeyConfigs[index].CredentialUID)
	}
}

func TestManagedConsoleRoutesRejectCrossProviderCredentialBeforeNetworkAccess(t *testing.T) {
	const accountUID = "acct_mimo_fixture_boundary"
	const credentialUID = "cred_mimo_fixture_boundary"
	const key = "fixture-boundary-key"
	cfg, cleanup := createTestConfigManager(t, config.Config{
		ManagedAccounts: []config.ManagedAccountConfig{{
			AccountUID: accountUID, ProviderID: "mimo", Name: "fixture",
			Credentials: []config.ManagedAccountCredential{{CredentialUID: credentialUID, APIKey: key}},
		}},
		Upstream: []config.UpstreamConfig{{
			AccountUID: accountUID, ChannelUID: "ch_fixture_mimo_boundary", ProviderID: "mimo", AutoManaged: true,
			ServiceType: "claude", BaseURL: "http://127.0.0.1:1", APIKeys: []string{key},
			APIKeyConfigs: []config.APIKeyConfig{{CredentialUID: credentialUID, Key: key, BaseURL: "http://127.0.0.1:1"}},
		}},
	})
	t.Cleanup(cleanup)
	cfg.CloseWatcher()
	router := setupAutoManagedRouter(&AutoManagedDeps{CfgManager: cfg})
	path := "/api/accounts/" + accountUID + "/credentials/" + credentialUID
	for _, item := range []struct{ resource, authField string }{
		{"compshare-console-cookie", "cookie"},
		{"kimi-console-token", "token"},
	} {
		t.Run(item.resource, func(t *testing.T) {
			endpoint := path + "/" + item.resource
			for _, other := range []struct {
				method, path string
				want         int
			}{
				{http.MethodPut, endpoint, http.StatusBadRequest},
				{http.MethodPost, endpoint + "/refresh", http.StatusNotFound},
				{http.MethodPut, "/api/accounts/missing/credentials/missing/" + item.resource, http.StatusNotFound},
				{http.MethodDelete, "/api/accounts/missing/credentials/missing/" + item.resource, http.StatusBadRequest},
			} {
				response := performJSONRequest(t, router, other.method, other.path, map[string]string{item.authField: "fixture-do-not-persist"})
				require.Equal(t, other.want, response.Code, response.Body.String())
				require.NotContains(t, response.Body.String(), "fixture-do-not-persist")
			}
		})
	}
	credential, ok := cfg.GetManagedAccountCredential(accountUID, credentialUID)
	require.True(t, ok)
	require.Nil(t, credential.CompshareConsole)
	require.Nil(t, credential.KimiConsole)
}
