package channels

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/middleware"
	"github.com/stretchr/testify/require"
)

const testUnifiedChannel = "ch_lifecycle"
const unifiedChannelsPath = "/api/channels"

func newUnifiedChannelTestApp(t *testing.T) (*fiber.App, *config.ConfigManager) {
	t.Helper()
	cfg := config.Config{ChatUpstream: []config.UpstreamConfig{{
		ChannelUID: testUnifiedChannel, ServiceType: "openai", BaseURL: "https://chat.example.test",
		APIKeys: []string{"example-original-key"}, Status: "active", SupportedModels: []string{"legacy-model"},
	}}}
	data, err := json.Marshal(cfg)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(path, data, 0o600))
	manager, err := config.NewConfigManager(path, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })

	app := httpbridge.NewApp()
	app.Use(func(c fiber.Ctx) error {
		middleware.SetAdminPrincipal(c, middleware.AdminPrincipal{ID: "test-admin", Role: "admin"})
		return c.Next()
	})
	RegisterRoutes(app.Group("/api"), manager, nil)
	return app, manager
}

func unifiedChannelRequest(t *testing.T, app *fiber.App, method, path, body, revision string, wantStatus int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if revision != "" {
		req.Header.Set("If-Match", revision)
	}
	response := httptest.NewRecorder()
	httpbridge.Handler(app).ServeHTTP(response, req)
	require.Equalf(t, wantStatus, response.Code, "%s %s: %s", method, path, response.Body.String())
	return response
}

func TestUnifiedChannelsCreateAndDeleteAcrossKinds(t *testing.T) {
	app, manager := newUnifiedChannelTestApp(t)
	unifiedChannelRequest(t, app, http.MethodPost, unifiedChannelsPath, "{", "", http.StatusBadRequest)
	unifiedChannelRequest(t, app, http.MethodPost, unifiedChannelsPath, `{"kind":"unknown"}`, "", http.StatusBadRequest)
	unifiedChannelRequest(t, app, http.MethodPost, unifiedChannelsPath,
		`{"kind":"images","baseUrl":"https://images.example.test","serviceType":"openai","apiKeys":["image-example-key"],"supportedModels":["image-model"]}`, "", http.StatusOK)
	response := unifiedChannelRequest(t, app, http.MethodGet, unifiedChannelsPath, "", "", http.StatusOK)
	var result ListResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
	require.Equal(t, config.ChannelSchemaVersion, result.SchemaVersion)
	require.Len(t, result.Channels, 2)
	require.Len(t, result.Capabilities, 2)
	require.NotContains(t, response.Body.String(), "example-original-key")
	require.NotContains(t, response.Body.String(), "image-example-key")

	endpoint := unifiedChannelsPath + "/" + testUnifiedChannel
	unifiedChannelRequest(t, app, http.MethodGet, unifiedChannelsPath+"/missing", "", "", http.StatusNotFound)
	unifiedChannelRequest(t, app, http.MethodDelete, endpoint, "", "", http.StatusOK)
	unifiedChannelRequest(t, app, http.MethodDelete, endpoint, "", "", http.StatusNotFound)
	cfg := manager.GetConfig()
	require.Empty(t, cfg.ChatUpstream)
	require.Len(t, cfg.ImagesUpstream, 1)
	require.Equal(t, []string{"image-model"}, cfg.ImagesUpstream[0].SupportedModels)
}

func TestUnifiedChannelKeyChangesUseHashes(t *testing.T) {
	app, manager := newUnifiedChannelTestApp(t)
	endpoint := unifiedChannelsPath + "/" + testUnifiedChannel
	const added = "example-added-key"
	const body = `{"apiKey":"` + added + `"}`
	unifiedChannelRequest(t, app, http.MethodPost, unifiedChannelsPath+"/missing/keys", body, "", http.StatusNotFound)
	unifiedChannelRequest(t, app, http.MethodPost, endpoint+"/keys", "{", "", http.StatusBadRequest)
	unifiedChannelRequest(t, app, http.MethodPost, endpoint+"/keys", `{"apiKey":" "}`, "", http.StatusBadRequest)
	unifiedChannelRequest(t, app, http.MethodPost, endpoint+"/keys", body, "", http.StatusOK)
	unifiedChannelRequest(t, app, http.MethodPost, endpoint+"/keys", body, "", http.StatusBadRequest)

	views := unifiedChannelRequest(t, app, http.MethodGet, unifiedChannelsPath, "", "", http.StatusOK)
	var result ListResponse
	require.NoError(t, json.Unmarshal(views.Body.Bytes(), &result))
	require.Len(t, result.Channels, 1)
	detail := unifiedChannelRequest(t, app, http.MethodGet, unifiedChannelsPath+"/"+result.Channels[0].ChannelUID, "", "", http.StatusOK)
	var channel GetResponse
	require.NoError(t, json.Unmarshal(detail.Body.Bytes(), &channel))
	require.NotEmpty(t, channel.Revision)
	require.Len(t, channel.Channel.Keys, 2)
	require.Len(t, channel.Capabilities, 1)
	require.NotContains(t, detail.Body.String(), added)

	unifiedChannelRequest(t, app, http.MethodDelete, endpoint+"/keys/"+added, "", "", http.StatusNotFound)
	keyPath := endpoint + "/keys/" + config.ChannelKeyHash(added)
	unifiedChannelRequest(t, app, http.MethodDelete, keyPath, "", "", http.StatusOK)
	unifiedChannelRequest(t, app, http.MethodDelete, keyPath, "", "", http.StatusNotFound)
	upstream := manager.GetConfig().ChatUpstream[0]
	require.Equal(t, []string{"example-original-key"}, upstream.APIKeys)
	require.Contains(t, upstream.HistoricalAPIKeys, added)
}

func TestUnifiedChannelModelImportStagesAndApprovesChanges(t *testing.T) {
	app, manager := newUnifiedChannelTestApp(t)
	endpoint := unifiedChannelsPath + "/" + testUnifiedChannel + "/model-import"
	unifiedChannelRequest(t, app, http.MethodGet, endpoint+"?protocol=responses", "", "", http.StatusNotFound)
	initial := unifiedChannelRequest(t, app, http.MethodGet, endpoint+"?protocol=chat", "", "", http.StatusOK)
	require.Equal(t, "no-store", initial.Header().Get("Cache-Control"))
	etag := initial.Header().Get("ETag")
	require.NotEmpty(t, etag)

	for _, invalid := range []string{`{}`, `{"enabled":null}`, `{"enabled":true,"unexpected":true}`, `{"enabled":true} {}`} {
		unifiedChannelRequest(t, app, http.MethodPut, endpoint+"/policy", invalid, etag, http.StatusBadRequest)
	}
	policy := unifiedChannelRequest(t, app, http.MethodPut, endpoint+"/policy", `{"enabled":true,"stripPrefix":"provider/"}`, etag, http.StatusOK)
	policyETag := policy.Header().Get("ETag")
	require.NotEmpty(t, policyETag)
	require.NotEqual(t, etag, policyETag)

	const models = `{"models":[{"id":"provider/catalog-model"}]}`
	unifiedChannelRequest(t, app, http.MethodPost, endpoint+"/preview", models, etag, http.StatusConflict)
	preview := unifiedChannelRequest(t, app, http.MethodPost, endpoint+"/preview", models, policyETag, http.StatusOK)
	require.Equal(t, "no-store", preview.Header().Get("Cache-Control"))
	var review config.ModelImportReview
	require.NoError(t, json.Unmarshal(preview.Body.Bytes(), &review))
	require.NotEmpty(t, review.ID)
	require.Len(t, review.Models, 1)
	require.Equal(t, "catalog-model", review.Models[0].ID)
	require.Equal(t, []string{"legacy-model"}, manager.GetConfig().ChatUpstream[0].SupportedModels)

	unifiedChannelRequest(t, app, http.MethodPost, endpoint+"/approve", `{"reviewId":"missing"}`, "", http.StatusConflict)
	approved := unifiedChannelRequest(t, app, http.MethodPost, endpoint+"/approve", `{"reviewId":"`+review.ID+`"}`, "", http.StatusOK)
	var state config.ModelImportView
	require.NoError(t, json.Unmarshal(approved.Body.Bytes(), &state))
	require.Nil(t, state.State.Pending)
	require.Equal(t, review.Models, state.State.Approved)
	require.Equal(t, []string{"provider/catalog-model"}, manager.GetConfig().ChatUpstream[0].SupportedModels)

	unifiedChannelRequest(t, app, http.MethodDelete, endpoint, `{}`, etag, http.StatusConflict)
	removed := unifiedChannelRequest(t, app, http.MethodDelete, endpoint, `{}`, approved.Header().Get("ETag"), http.StatusOK)
	var removal config.ModelImportView
	require.NoError(t, json.Unmarshal(removed.Body.Bytes(), &removal))
	require.False(t, removal.Configured)
	require.Equal(t, []string{"provider/catalog-model"}, manager.GetConfig().ChatUpstream[0].SupportedModels)
}
