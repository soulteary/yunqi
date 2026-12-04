package images

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/handlers"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestImagesChannelAdministrationPersistsOrderKeysAndState(t *testing.T) {
	manager := newImagesTestConfigManager(t)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	manager.CloseWatcher()
	usage := metrics.NewMetricsManager()
	t.Cleanup(usage.Stop)
	sch := scheduler.NewChannelScheduler(manager, nil, nil, nil, nil, usage, nil, nil)
	t.Cleanup(sch.GetVectorsMetricsManager().Stop)
	t.Cleanup(sch.Stop)

	const path = "/api/images/channels"
	app := httpbridge.NewApp()
	app.Get(path, GetUpstreams(manager))
	app.Post(path, AddUpstream(manager))
	app.Put(path+"/:id", UpdateUpstream(manager, sch))
	app.Delete(path+"/:id", DeleteUpstream(manager, sch))
	app.Post(path+"/:id/keys", AddApiKey(manager))
	app.Post(path+"/:id/keys/move-to-top", handlers.APIKeyFromBody(MoveApiKeyToTop(manager)))
	app.Post(path+"/:id/keys/move-to-bottom", handlers.APIKeyFromBody(MoveApiKeyToBottom(manager)))
	app.Post(path+"/:id/keys/remove", handlers.APIKeyFromBody(DeleteApiKey(manager)))
	app.Post(path+"/reorder", ReorderChannels(manager))
	app.Patch(path+"/:id/status", SetChannelStatus(manager))
	app.Post(path+"/:id/promotion", SetChannelPromotion(manager))
	app.Get(path+"/:id/ping", PingChannel(manager))
	handler := httpbridge.Handler(app)
	request := func(method, suffix, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path+suffix, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		require.Equalf(t, want, response.Code, "%s %s: %s", method, suffix, response.Body.String())
		return response
	}

	request(http.MethodPost, "", "{", http.StatusBadRequest)
	request(http.MethodPost, "", `{"baseUrl":"https://unsupported.example.test","serviceType":"gemini"}`, http.StatusBadRequest)
	require.Empty(t, manager.GetConfig().ImagesUpstream)

	request(http.MethodPost, "", `{"baseUrl":"https://primary.example.test","serviceType":"openai","apiKeys":["primary-key"]}`, http.StatusOK)
	request(http.MethodPost, "", `{"baseUrl":"https://secondary.example.test","serviceType":"openai","apiKeys":["secondary-key"],"placement":"front"}`, http.StatusOK)
	request(http.MethodPut, "/bad", `{}`, http.StatusBadRequest)
	request(http.MethodPut, "/99", `{"description":"absent"}`, http.StatusInternalServerError)
	request(http.MethodPut, "/0", "{", http.StatusBadRequest)
	request(http.MethodPut, "/0", `{"description":"Regional endpoint"}`, http.StatusOK)
	request(http.MethodPost, "/reorder", "{", http.StatusBadRequest)
	request(http.MethodPost, "/reorder", `{"order":[99]}`, http.StatusBadRequest)
	request(http.MethodPost, "/reorder", `{"order":[1,0]}`, http.StatusOK)
	request(http.MethodPatch, "/0/status", `{"status":"disabled"}`, http.StatusOK)
	request(http.MethodPost, "/0/promotion", `{"duration":60}`, http.StatusOK)

	listed := request(http.MethodGet, "", "", http.StatusOK)
	var view struct {
		Channels []struct {
			BaseURL     string `json:"baseUrl"`
			Description string `json:"description"`
			Status      string `json:"status"`
			Priority    int    `json:"priority"`
		} `json:"channels"`
	}
	require.NoError(t, json.Unmarshal(listed.Body.Bytes(), &view))
	require.Len(t, view.Channels, 2)
	require.Equal(t, "https://secondary.example.test", view.Channels[0].BaseURL)
	require.Equal(t, "Regional endpoint", view.Channels[0].Description)
	require.Equal(t, "disabled", view.Channels[0].Status)
	require.Greater(t, view.Channels[0].Priority, view.Channels[1].Priority)
	initial := manager.GetConfig().ImagesUpstream[0]
	require.NotNil(t, initial.PromotionUntil)
	request(http.MethodPatch, "/0/status", `{"status":"active"}`, http.StatusOK)
	request(http.MethodPost, "/0/promotion", `{"duration":0}`, http.StatusOK)
	require.Nil(t, manager.GetConfig().ImagesUpstream[0].PromotionUntil)

	const additional = `{"apiKey":"new-key"}`
	for _, tt := range []struct {
		suffix, body string
		status       int
		keys         []string
	}{
		{"/bad/keys", additional, http.StatusBadRequest, initial.APIKeys},
		{"/0/keys", "{", http.StatusBadRequest, initial.APIKeys},
		{"/99/keys", additional, http.StatusNotFound, initial.APIKeys},
		{"/0/keys", additional, http.StatusOK, []string{"secondary-key", "new-key"}},
		{"/0/keys", additional, http.StatusBadRequest, []string{"secondary-key", "new-key"}},
		{"/99/keys/move-to-top", additional, http.StatusBadRequest, []string{"secondary-key", "new-key"}},
		{"/0/keys/move-to-top", additional, http.StatusOK, []string{"new-key", "secondary-key"}},
		{"/99/keys/move-to-bottom", additional, http.StatusBadRequest, []string{"new-key", "secondary-key"}},
		{"/0/keys/move-to-bottom", additional, http.StatusOK, []string{"secondary-key", "new-key"}},
		{"/0/keys/remove", additional, http.StatusOK, initial.APIKeys},
		{"/0/keys/remove", additional, http.StatusNotFound, initial.APIKeys},
		{"/99/keys/remove", additional, http.StatusNotFound, initial.APIKeys},
	} {
		request(http.MethodPost, tt.suffix, tt.body, tt.status)
		require.Equal(t, tt.keys, manager.GetConfig().ImagesUpstream[0].APIKeys)
	}
	require.Contains(t, manager.GetConfig().ImagesUpstream[0].HistoricalAPIKeys, "new-key")

	beforeDelete := manager.GetConfig().ImagesUpstream
	for _, upstream := range beforeDelete {
		usage.RecordSuccess(upstream.BaseURL, upstream.APIKeys[0], upstream.ServiceType, "example-model")
	}
	request(http.MethodGet, "/bad/ping", "", http.StatusBadRequest)
	request(http.MethodGet, "/99/ping", "", http.StatusNotFound)
	request(http.MethodDelete, "/bad", "", http.StatusBadRequest)
	request(http.MethodDelete, "/99", "", http.StatusNotFound)
	request(http.MethodDelete, "/0", "", http.StatusOK)
	require.Len(t, manager.GetConfig().ImagesUpstream, 1)
	require.Nil(t, usage.GetKeyMetrics(beforeDelete[0].BaseURL, beforeDelete[0].APIKeys[0], beforeDelete[0].ServiceType))
	require.NotNil(t, usage.GetKeyMetrics(beforeDelete[1].BaseURL, beforeDelete[1].APIKeys[0], beforeDelete[1].ServiceType))
}
