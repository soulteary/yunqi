package chat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

const chatAdminPath = "/api/chat/channels"

func chatAdminRequest(app *fiber.App, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, chatAdminPath+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	httpbridge.Handler(app).ServeHTTP(response, req)
	return response
}

func TestChatChannelAdminRoundTripClearsDeletedChannelMetrics(t *testing.T) {
	manager := setupChatConfigManager(t, nil)
	chatMetrics := metrics.NewMetricsManager()
	t.Cleanup(chatMetrics.Stop)
	sch := scheduler.NewChannelScheduler(manager, nil, nil, nil, chatMetrics, nil, nil, nil)
	t.Cleanup(sch.GetVectorsMetricsManager().Stop)
	t.Cleanup(sch.Stop)

	app := httpbridge.NewApp()
	app.Get(chatAdminPath, GetUpstreams(manager))
	app.Post(chatAdminPath, AddUpstream(manager))
	app.Put(chatAdminPath+"/:id", UpdateUpstream(manager, sch))
	app.Delete(chatAdminPath+"/:id", DeleteUpstream(manager, sch))
	app.Post(chatAdminPath+"/reorder", ReorderChannels(manager))
	app.Patch(chatAdminPath+"/:id/status", SetChannelStatus(manager))
	app.Post(chatAdminPath+"/:id/promotion", SetChannelPromotion(manager))

	for _, request := range []struct {
		method, path, body string
		wantStatus         int
	}{
		{http.MethodPost, "", "{", http.StatusBadRequest},
		{http.MethodPost, "", `{"baseUrl":"https://primary.example.test","serviceType":"openai","apiKeys":["example-primary-key"],"placement":"back"}`, http.StatusOK},
		{http.MethodPost, "", `{"baseUrl":"https://secondary.example.test","serviceType":"openai","apiKeys":["example-secondary-key"],"placement":"front"}`, http.StatusOK},
		{http.MethodPut, "/invalid", `{}`, http.StatusBadRequest},
		{http.MethodPut, "/0", "{", http.StatusBadRequest},
		{http.MethodPut, "/0", `{"description":"Regional endpoint"}`, http.StatusOK},
		{http.MethodPost, "/reorder", "{", http.StatusBadRequest},
		{http.MethodPost, "/reorder", `{"order":[999]}`, http.StatusBadRequest},
		{http.MethodPost, "/reorder", `{"order":[1,0]}`, http.StatusOK},
		{http.MethodPatch, "/0/status", `{"status":"invalid"}`, http.StatusBadRequest},
		{http.MethodPatch, "/0/status", `{"status":"disabled"}`, http.StatusOK},
		{http.MethodPatch, "/0/status", `{"status":"active"}`, http.StatusOK},
		{http.MethodPost, "/0/promotion", `{"duration":60}`, http.StatusOK},
	} {
		response := chatAdminRequest(app, request.method, request.path, request.body)
		require.Equalf(t, request.wantStatus, response.Code, "%s %s %s: %s", request.method, request.path, request.body, response.Body.String())
	}

	response := chatAdminRequest(app, http.MethodGet, "", "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var view struct {
		Channels []struct {
			BaseURL, Status, Description string
			Priority                     int
			PromotionUntil               *time.Time
		}
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &view))
	require.Len(t, view.Channels, 2)
	require.Equal(t, "https://secondary.example.test", view.Channels[0].BaseURL)
	require.Equal(t, "Regional endpoint", view.Channels[0].Description)
	require.Equal(t, "active", view.Channels[0].Status)
	require.Greater(t, view.Channels[0].Priority, view.Channels[1].Priority)
	require.NotNil(t, view.Channels[0].PromotionUntil)

	cleared := chatAdminRequest(app, http.MethodPost, "/0/promotion", `{"duration":0}`)
	require.Equal(t, http.StatusOK, cleared.Code, cleared.Body.String())
	cfg := manager.GetConfig()
	require.Nil(t, cfg.ChatUpstream[0].PromotionUntil)
	for _, upstream := range cfg.ChatUpstream {
		chatMetrics.RecordSuccess(upstream.BaseURL, upstream.APIKeys[0], "openai", "example-model")
	}

	require.Equal(t, http.StatusBadRequest, chatAdminRequest(app, http.MethodDelete, "/invalid", "").Code)
	require.Equal(t, http.StatusNotFound, chatAdminRequest(app, http.MethodDelete, "/999", "").Code)
	deleted := chatAdminRequest(app, http.MethodDelete, "/0", "")
	require.Equal(t, http.StatusOK, deleted.Code, deleted.Body.String())
	require.Len(t, manager.GetConfig().ChatUpstream, 1)
	removed, retained := cfg.ChatUpstream[0], cfg.ChatUpstream[1]
	require.Nil(t, chatMetrics.GetKeyMetrics(removed.BaseURL, removed.APIKeys[0], "openai"))
	require.NotNil(t, chatMetrics.GetKeyMetrics(retained.BaseURL, retained.APIKeys[0], "openai"))
}

func TestChatChannelAdminKeyOrderAndRemoval(t *testing.T) {
	manager := setupChatConfigManager(t, []config.UpstreamConfig{{
		Name: "Test upstream", ServiceType: "openai", BaseURL: "https://primary.example.test",
		APIKeys: []string{"original-key"},
	}})
	app := httpbridge.NewApp()
	app.Post(chatAdminPath+"/:id/keys", AddApiKey(manager))
	app.Post(chatAdminPath+"/:id/keys/move-to-top", handlers.APIKeyFromBody(MoveApiKeyToTop(manager)))
	app.Post(chatAdminPath+"/:id/keys/move-to-bottom", handlers.APIKeyFromBody(MoveApiKeyToBottom(manager)))
	app.Post(chatAdminPath+"/:id/keys/remove", handlers.APIKeyFromBody(DeleteApiKey(manager)))

	const added = `{"apiKey":"added-key"}`
	for _, tt := range []struct {
		path, body string
		status     int
		keys       []string
	}{
		{"/invalid/keys", added, http.StatusBadRequest, []string{"original-key"}},
		{"/0/keys", "{", http.StatusBadRequest, []string{"original-key"}},
		{"/20/keys", added, http.StatusNotFound, []string{"original-key"}},
		{"/0/keys", added, http.StatusOK, []string{"original-key", "added-key"}},
		{"/0/keys", added, http.StatusBadRequest, []string{"original-key", "added-key"}},
		{"/0/keys/move-to-top", added, http.StatusOK, []string{"added-key", "original-key"}},
		{"/0/keys/move-to-bottom", added, http.StatusOK, []string{"original-key", "added-key"}},
		{"/0/keys/move-to-top", `{"apiKey":"unknown"}`, http.StatusOK, []string{"original-key", "added-key"}},
		{"/0/keys/move-to-bottom", `{"apiKey":"unknown"}`, http.StatusOK, []string{"original-key", "added-key"}},
		{"/50/keys/move-to-top", added, http.StatusBadRequest, []string{"original-key", "added-key"}},
		{"/50/keys/move-to-bottom", added, http.StatusBadRequest, []string{"original-key", "added-key"}},
		{"/50/keys/remove", added, http.StatusNotFound, []string{"original-key", "added-key"}},
		{"/0/keys/remove", added, http.StatusOK, []string{"original-key"}},
		{"/0/keys/remove", added, http.StatusNotFound, []string{"original-key"}},
	} {
		response := chatAdminRequest(app, http.MethodPost, tt.path, tt.body)
		require.Equalf(t, tt.status, response.Code, "%s %s: %s", tt.path, tt.body, response.Body.String())
		require.Equal(t, tt.keys, manager.GetConfig().ChatUpstream[0].APIKeys)
	}
	require.Contains(t, manager.GetConfig().ChatUpstream[0].HistoricalAPIKeys, "added-key")
}
