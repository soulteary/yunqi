package messages

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestMessagesChannelKeyOperationsPersistOrderAndDeleteOnlySelectedKey(t *testing.T) {
	cm := setupTestConfigManager(t, []config.UpstreamConfig{{
		Name: "fixture", BaseURL: "https://provider.example.test", APIKeys: []string{"fixture-primary", "fixture-secondary", "fixture-third"},
	}})
	cm.CloseWatcher()
	app := httpbridge.NewApp()
	app.Post("/messages/channels/:id/keys/:apiKey/top", MoveApiKeyToTop(cm))
	app.Post("/messages/channels/:id/keys/:apiKey/bottom", MoveApiKeyToBottom(cm))
	app.Delete("/messages/channels/:id/keys/:apiKey", DeleteApiKey(cm))
	handler := httpbridge.Handler(app)

	for _, tc := range []struct {
		method, path string
		status       int
		keys         []string
	}{
		{http.MethodPost, "/0/keys/fixture-third/top", http.StatusOK, []string{"fixture-third", "fixture-primary", "fixture-secondary"}},
		{http.MethodPost, "/0/keys/fixture-third/bottom", http.StatusOK, []string{"fixture-primary", "fixture-secondary", "fixture-third"}},
		{http.MethodDelete, "/0/keys/fixture-secondary", http.StatusOK, []string{"fixture-primary", "fixture-third"}},
		{http.MethodDelete, "/0/keys/fixture-secondary", http.StatusNotFound, []string{"fixture-primary", "fixture-third"}},
		{http.MethodDelete, "/80/keys/fixture-primary", http.StatusNotFound, []string{"fixture-primary", "fixture-third"}},
		{http.MethodDelete, "/bad/keys/fixture-primary", http.StatusBadRequest, []string{"fixture-primary", "fixture-third"}},
		{http.MethodPost, "/bad/keys/fixture-primary/top", http.StatusBadRequest, []string{"fixture-primary", "fixture-third"}},
		{http.MethodPost, "/bad/keys/fixture-primary/bottom", http.StatusBadRequest, []string{"fixture-primary", "fixture-third"}},
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(tc.method, "/messages/channels"+tc.path, nil))
		require.Equal(t, tc.status, response.Code, "request %s %s", tc.method, tc.path)
		require.Equal(t, tc.keys, cm.GetConfig().Upstream[0].APIKeys, "request %s %s", tc.method, tc.path)
	}
}
