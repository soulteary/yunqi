package channels

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/middleware"
	"github.com/stretchr/testify/require"
)

func TestUnifiedChannelMutationReportsConfigWriteFailures(t *testing.T) {
	const uid, key = "fixture-write-failure", "fixture-original-key"
	cfg := config.Config{ChatUpstream: []config.UpstreamConfig{{
		ChannelUID: uid, ServiceType: "openai", BaseURL: "https://fixture.invalid", APIKeys: []string{key}, Status: "active",
	}}}
	data, err := json.Marshal(cfg)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(path, data, 0600))
	manager, err := config.NewConfigManager(path, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	manager.CloseWatcher()
	app := httpbridge.NewApp()
	app.Use(func(c fiber.Ctx) error {
		middleware.SetAdminPrincipal(c, middleware.AdminPrincipal{ID: "fixture-admin", Role: "admin"})
		return c.Next()
	})
	RegisterRoutes(app.Group("/api"), manager, nil)
	endpoint := unifiedChannelsPath + "/" + uid
	before := unifiedChannelRequest(t, app, http.MethodGet, endpoint+"/model-import", "", "", http.StatusOK)
	backup := path + ".before"
	require.NoError(t, os.Rename(path, backup))
	require.NoError(t, os.Mkdir(path, 0700))

	for _, test := range []struct{ method, path, body, revision, message string }{
		{http.MethodPut, endpoint + "/model-import/policy", `{"enabled":true}`, before.Header().Get("ETag"), "model import persistence failed"},
		{http.MethodPost, unifiedChannelsPath, `{"kind":"messages","serviceType":"claude","baseUrl":"https://second.invalid"}`, "", "Failed to create channel"},
		{http.MethodPut, endpoint, `{"noVision":true}`, "", "Failed to update channel"},
		{http.MethodPost, endpoint + "/keys", `{"apiKey":"fixture-new-key"}`, "", "Failed to add key"},
		{http.MethodDelete, endpoint + "/keys/" + config.ChannelKeyHash(key), "", "", "Failed to remove key"},
		{http.MethodDelete, endpoint, "", "", "Failed to delete channel"},
	} {
		response := unifiedChannelRequest(t, app, test.method, test.path, test.body, test.revision, http.StatusInternalServerError)
		require.Contains(t, response.Body.String(), test.message)
		require.NotContains(t, response.Body.String(), key)
	}
	saved, err := os.ReadFile(backup)
	require.NoError(t, err)
	require.Contains(t, string(saved), uid)
	require.NotContains(t, string(saved), "fixture-new-key")
}
