package channels

import (
	"net/http"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/middleware"
	"github.com/stretchr/testify/require"
)

func TestUnifiedChannelManagementRejectsMalformedAndOversizedInputs(t *testing.T) {
	app, manager := newUnifiedChannelTestApp(t)
	endpoint := unifiedChannelsPath + "/" + testUnifiedChannel
	const missing = unifiedChannelsPath + "/fixture-missing"
	before := manager.GetConfig().ChatUpstream[0]
	for _, test := range []struct {
		method, path, body, message string
		status                      int
	}{
		{http.MethodPut, missing, `{}`, "channel not found", http.StatusNotFound},
		{http.MethodPut, endpoint, `{"name":true}`, "Invalid request body", http.StatusBadRequest},
		{http.MethodDelete, missing + "/keys/fixture-key-hash", "", "channel not found", http.StatusNotFound},
		{http.MethodPost, endpoint + "/request-preview", strings.Repeat(" ", 65537), "preview input exceeds limit", http.StatusBadRequest},
		{http.MethodPost, endpoint + "/request-preview", `{`, "invalid preview input", http.StatusBadRequest},
		{http.MethodPost, endpoint + "/request-preview", `{"protocol":"images","body":{}}`, "preview requires an existing", http.StatusNotFound},
		{http.MethodPost, endpoint + "/request-preview", `{"protocol":"chat","body":[]}`, "sample must be a JSON object", http.StatusBadRequest},
		{http.MethodPut, endpoint + "/model-import/policy", strings.Repeat(" ", 65537), "model import input exceeds size limit", http.StatusBadRequest},
		{http.MethodPut, endpoint + "/model-import/policy", `{"enabled":true}`, "model import review is stale", http.StatusConflict},
		{http.MethodPost, endpoint + "/model-import/preview", `{"models":[{"id":"fixture-model"}]}`, "configure model import policy before preview", http.StatusBadRequest},
		{http.MethodPost, endpoint + "/model-import/preview", `{"models":false}`, "invalid model import input", http.StatusBadRequest},
		{http.MethodPost, endpoint + "/model-import/approve", `{"reviewId":false}`, "invalid model import input", http.StatusBadRequest},
		{http.MethodDelete, endpoint + "/model-import", `{"allowUnrestricted":true} {}`, "invalid model import input", http.StatusBadRequest},
	} {
		report := unifiedChannelRequest(t, app, test.method, test.path, test.body, "", test.status)
		require.Contains(t, report.Body.String(), test.message)
		require.NotContains(t, report.Body.String(), "example-original-key")
	}
	require.Equal(t, before, manager.GetConfig().ChatUpstream[0])
}

func TestLogicalChannelModelImportRequiresOneProtocolAndWriteAuthorization(t *testing.T) {
	app, manager := newUnifiedChannelTestApp(t)
	chat := manager.GetConfig().ChatUpstream[0]
	require.NoError(t, manager.AddResponsesUpstream(config.UpstreamConfig{
		ChannelUID: "fixture-responses-channel", LogicalChannelUID: chat.LogicalChannelUID,
		AccountUID: chat.AccountUID, BaseURL: chat.BaseURL, ServiceType: "responses", APIKeys: chat.APIKeys,
	}))
	updated := manager.GetConfig()
	require.NotEmpty(t, updated.ChatUpstream[0].LogicalChannelUID)
	require.Equal(t, updated.ChatUpstream[0].LogicalChannelUID, updated.ResponsesUpstream[0].LogicalChannelUID)
	endpoint := unifiedChannelsPath + "/" + updated.ChatUpstream[0].LogicalChannelUID + "/model-import"
	response := unifiedChannelRequest(t, app, http.MethodGet, endpoint, "", "", http.StatusBadRequest)
	require.Contains(t, response.Body.String(), "select a single channel protocol")
	response = unifiedChannelRequest(t, app, http.MethodGet, endpoint+"?protocol=chat", "", "", http.StatusOK)
	require.NotEmpty(t, response.Header().Get("ETag"))

	viewer := httpbridge.NewApp()
	viewer.Use(func(c fiber.Ctx) error {
		middleware.SetAdminPrincipal(c, middleware.AdminPrincipal{ID: "fixture-reader", Role: "viewer", ChannelUIDs: []string{testUnifiedChannel}})
		return c.Next()
	})
	RegisterRoutes(viewer.Group("/api"), manager, nil)
	physical := unifiedChannelsPath + "/" + testUnifiedChannel + "/model-import"
	unifiedChannelRequest(t, viewer, http.MethodGet, physical, "", "", http.StatusOK)
	unifiedChannelRequest(t, viewer, http.MethodPut, physical+"/policy", `{"enabled":true}`, response.Header().Get("ETag"), http.StatusForbidden)
	unifiedChannelRequest(t, viewer, http.MethodPost, physical+"/preview", `{"models":[]}`, "", http.StatusForbidden)
	unifiedChannelRequest(t, viewer, http.MethodPost, physical+"/approve", `{"reviewId":"fixture-review"}`, "", http.StatusForbidden)
	unifiedChannelRequest(t, viewer, http.MethodDelete, physical, `{}`, "", http.StatusForbidden)
	require.Nil(t, manager.GetConfig().ChatUpstream[0].ModelImport)
}
