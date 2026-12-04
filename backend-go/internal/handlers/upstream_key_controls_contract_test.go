package handlers

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestUpstreamKeyControlsValidateScopeAndApplyOnlyRequestedRestrictions(t *testing.T) {
	cm := newSettingsTestConfigManager(t)
	cm.CloseWatcher()
	const apiType = "Messages"
	const key, sibling, other = "fixture-key-primary", "fixture-key-sibling", "fixture-key-other-group"
	const model = "restricted-model"
	require.NoError(t, cm.AddUpstream(config.UpstreamConfig{
		ChannelUID: "fixture-keys-channel", ServiceType: "claude", BaseURL: "https://key-controls.invalid",
		APIKeys:       []string{key, sibling, other},
		APIKeyConfigs: []config.APIKeyConfig{{Key: key, QuotaGroup: "group-a"}, {Key: sibling, QuotaGroup: "group-a"}, {Key: other, QuotaGroup: "group-b"}},
	}))
	const path = "/channels/0/keys/"
	app := httpbridge.NewApp()
	routes := app.Group("/channels/:id/keys")
	routes.Post("/suspend", SuspendAPIKey(cm, apiType))
	routes.Post("/resume", ResumeAPIKey(cm, apiType))
	routes.Post("/restore", RestoreBlacklistedKey(cm, apiType))
	routes.Post("/restore-model", RestoreKeyModel(cm, apiType))
	routes.Post("/disable-group-model", DisableGroupModel(cm, apiType))
	routes.Post("/restore-group-model", RestoreGroupModel(cm, apiType))
	handler := httpbridge.Handler(app)
	keyBody := `{"apiKey":"` + key + `"}`
	modelBody := `{"apiKey":"` + key + `","model":"` + model + `"}`
	before := cm.GetConfig().Upstream[0]
	for _, action := range []string{"suspend", "resume", "restore", "restore-model", "disable-group-model", "restore-group-model"} {
		t.Run("invalid "+action, func(t *testing.T) {
			for _, tc := range []struct{ prefix, body string }{
				{"/channels/not-a-number/keys/", modelBody},
				{path, `{}`},
				{"/channels/-1/keys/", modelBody},
			} {
				expectCredentialHandlerRequest(t, handler, http.MethodPost, tc.prefix+action, tc.body, http.StatusBadRequest)
			}
		})
	}
	require.Equal(t, before, cm.GetConfig().Upstream[0])

	expectCredentialHandlerRequest(t, handler, http.MethodPost, path+"suspend", keyBody, http.StatusOK)
	suspended := cm.GetConfig().Upstream[0]
	require.Contains(t, suspended.APIKeys, key)
	configByKey := func(channel config.UpstreamConfig, match string) config.APIKeyConfig {
		for _, candidate := range channel.APIKeyConfigs {
			if candidate.Key == match {
				return candidate
			}
		}
		t.Fatalf("configuration for %s missing", match)
		return config.APIKeyConfig{}
	}
	require.NotNil(t, configByKey(suspended, key).Enabled)
	require.False(t, *configByKey(suspended, key).Enabled)
	require.Nil(t, configByKey(suspended, sibling).Enabled)
	expectCredentialHandlerRequest(t, handler, http.MethodPost, path+"resume", keyBody, http.StatusOK)
	require.Nil(t, configByKey(cm.GetConfig().Upstream[0], key).Enabled)
	require.Equal(t, "group-a", configByKey(cm.GetConfig().Upstream[0], key).QuotaGroup)

	require.NoError(t, cm.BlacklistKey(apiType, 0, key, "authentication_error", "fixture upstream refusal"))
	blacklisted := cm.GetConfig().Upstream[0]
	require.True(t, blacklisted.IsKeyDisabledNow(key, time.Now()))
	expectCredentialHandlerRequest(t, handler, http.MethodPost, path+"restore", keyBody, http.StatusOK)
	restored := cm.GetConfig().Upstream[0]
	require.False(t, restored.IsKeyDisabledNow(key, time.Now()))
	require.Equal(t, "group-a", configByKey(restored, key).QuotaGroup)

	require.NoError(t, cm.DisableKeyModel(apiType, 0, key, model, "model_not_found", "fixture", ""))
	require.True(t, cm.IsKeyModelDisabled(apiType, 0, key, model))
	expectCredentialHandlerRequest(t, handler, http.MethodPost, path+"restore-model", modelBody, http.StatusOK)
	require.False(t, cm.IsKeyModelDisabled(apiType, 0, key, model))

	body := expectCredentialHandlerRequest(t, handler, http.MethodPost, path+"disable-group-model", modelBody, http.StatusOK)
	assertGroupRestrictionResponse(t, body, model)
	disabled := cm.GetConfig().Upstream[0]
	require.True(t, disabled.IsGroupModelDisabled(key, "group-a", model))
	require.True(t, disabled.IsGroupModelDisabled(sibling, "group-a", model))
	require.False(t, disabled.IsGroupModelDisabled(other, "group-b", model))
	body = expectCredentialHandlerRequest(t, handler, http.MethodPost, path+"restore-group-model",
		`{"quotaGroup":"group-a","model":"`+model+`"}`, http.StatusOK)
	assertGroupRestrictionResponse(t, body, model)
	require.Empty(t, cm.GetConfig().Upstream[0].DisabledGroupModels)
}

func assertGroupRestrictionResponse(t *testing.T, body []byte, model string) {
	t.Helper()
	var response struct {
		Success          bool   `json:"success"`
		QuotaGroup       string `json:"quotaGroup"`
		Model            string `json:"model"`
		AffectedKeyCount int    `json:"affectedKeyCount"`
	}
	require.NoError(t, json.Unmarshal(body, &response))
	require.True(t, response.Success)
	require.Equal(t, "group-a", response.QuotaGroup)
	require.Equal(t, model, response.Model)
	require.Equal(t, 2, response.AffectedKeyCount)
}
