package images

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestImagesChannelUpdateRenamesLogsAndResetsReplacementKeyFailures(t *testing.T) {
	manager := newImagesTestConfigManager(t)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	manager.CloseWatcher()
	const baseURL = "https://image-provider.example.test"
	require.NoError(t, manager.AddImagesUpstream(config.UpstreamConfig{
		Name: "old-channel", BaseURL: baseURL, ServiceType: "openai", APIKeys: []string{"previous-fixture-key"},
	}))
	initial := manager.GetConfig().ImagesUpstream[0]
	usage := metrics.NewMetricsManager()
	t.Cleanup(usage.Stop)
	sch := scheduler.NewChannelScheduler(manager, nil, nil, nil, nil, usage, nil, nil)
	t.Cleanup(sch.GetVectorsMetricsManager().Stop)
	t.Cleanup(sch.Stop)
	logs := sch.GetChannelLogStore(scheduler.ChannelKindImages)
	require.NotNil(t, logs)
	logs.Record("route-history", &metrics.ChannelLog{ChannelName: initial.Name, Status: metrics.StatusCompleted})
	logs.Record("another-history", &metrics.ChannelLog{ChannelName: "another-channel", Status: metrics.StatusCompleted})
	const newKey = "replacement-fixture-key"
	for i := 0; i < 10; i++ {
		usage.RecordFailure(baseURL, newKey, "openai", fmt.Sprintf("fixture-model-%d", i))
	}
	prior := usage.GetKeyMetrics(baseURL, newKey, "openai")
	require.NotNil(t, prior)
	require.Equal(t, metrics.CircuitStateOpen, prior.CircuitState)

	app := httpbridge.NewApp()
	app.Put("/channels/:id", UpdateUpstream(manager, sch))
	invalid := imageProbeResponse(app, http.MethodPut, "/channels/0", `{"serviceType":"gemini"}`)
	require.Equal(t, http.StatusBadRequest, invalid.Code)
	require.Equal(t, initial.Name, manager.GetConfig().ImagesUpstream[0].Name)
	response := imageProbeResponse(app, http.MethodPut, "/channels/0", `{"name":"new-channel","apiKeys":["replacement-fixture-key"]}`)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	channel := manager.GetConfig().ImagesUpstream[0]
	require.Equal(t, initial.ChannelUID, channel.ChannelUID)
	require.Equal(t, []string{newKey}, channel.APIKeys)
	require.Contains(t, channel.HistoricalAPIKeys, "previous-fixture-key")
	require.Equal(t, "new-channel", logs.Get("route-history")[0].ChannelName)
	require.Equal(t, "another-channel", logs.Get("another-history")[0].ChannelName)
	current := usage.GetKeyMetrics(baseURL, newKey, "openai")
	require.NotNil(t, current)
	require.Equal(t, metrics.CircuitStateClosed, current.CircuitState)
	require.Equal(t, prior.FailureCount, current.FailureCount)
}

func TestImagesChannelManagementReportsConfigurationWriteErrors(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, requestData string
	}{
		{"add channel", http.MethodPost, "/channels", `{"name":"new","baseUrl":"http://127.0.0.1:8765","serviceType":"openai","apiKeys":["added-fixture-key"]}`},
		{"delete channel", http.MethodDelete, "/channels/0", ""},
		{"add key", http.MethodPost, "/channels/0/keys", `{"apiKey":"added-fixture-key"}`},
		{"delete key", http.MethodPost, "/channels/0/remove", `{"apiKey":"initial-fixture-key"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "config.json")
			const original = `{"imagesUpstream":[{"name":"keep","baseUrl":"http://127.0.0.1:9876","serviceType":"openai","apiKeys":["initial-fixture-key"]}]}`
			require.NoError(t, os.WriteFile(configPath, []byte(original), 0600))
			manager, err := config.NewConfigManager(configPath, "")
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, manager.Close()) })
			manager.CloseWatcher()
			savedBytes, err := os.ReadFile(configPath)
			require.NoError(t, err)
			preserved := configPath + ".saved"
			require.NoError(t, os.Rename(configPath, preserved))
			require.NoError(t, os.Mkdir(configPath, 0700))

			app := httpbridge.NewApp()
			app.Post("/channels", AddUpstream(manager))
			app.Delete("/channels/:id", DeleteUpstream(manager, nil))
			app.Post("/channels/:id/keys", AddApiKey(manager))
			app.Post("/channels/:id/remove", handlers.APIKeyFromBody(DeleteApiKey(manager)))
			got := imageProbeResponse(app, tc.method, tc.path, tc.requestData)
			require.Equal(t, http.StatusInternalServerError, got.Code, got.Body.String())
			require.Contains(t, got.Body.String(), `"error"`)
			info, err := os.Stat(configPath)
			require.NoError(t, err)
			require.True(t, info.IsDir())
			data, err := os.ReadFile(preserved)
			require.NoError(t, err)
			require.True(t, bytes.Equal(savedBytes, data), "persisted configuration changed after write failure")
		})
	}
}

func TestImagesKeyManagementRejectsMissingKeyAndInvalidChannelID(t *testing.T) {
	manager := newImagesTestConfigManager(t)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	app := httpbridge.NewApp()
	app.Delete("/channels/:id/key/:apiKey?", DeleteApiKey(manager))
	app.Post("/channels/:id/top", handlers.APIKeyFromBody(MoveApiKeyToTop(manager)))
	app.Post("/channels/:id/bottom", handlers.APIKeyFromBody(MoveApiKeyToBottom(manager)))
	for _, tc := range []struct{ method, path, body, snippet string }{
		{http.MethodDelete, "/channels/bad/key/fixture", "", "Invalid upstream ID"},
		{http.MethodDelete, "/channels/0/key", "", "API key is required"},
		{http.MethodPost, "/channels/bad/top", `{"apiKey":"fixture"}`, "Invalid upstream ID"},
		{http.MethodPost, "/channels/bad/bottom", `{"apiKey":"fixture"}`, "Invalid upstream ID"},
	} {
		response := imageProbeResponse(app, tc.method, tc.path, tc.body)
		require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
		require.Contains(t, response.Body.String(), tc.snippet)
	}
}

func TestImageChannelModelsReportsMalformedTransportResponses(t *testing.T) {
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/abort/v1/models":
			connection, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = connection.Close()
		case "/partial/v1/models":
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, `{"data":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fixture.Close)
	manager := newImagesTestConfigManager(t)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	app := httpbridge.NewApp()
	app.Post("/channels/:id/models", GetChannelModels(manager))
	for _, tc := range []struct {
		name, baseURL, message string
		status                 int
	}{
		{"unsupported url scheme", "mailto:operator@example.test", "无效的 baseUrl", http.StatusBadRequest},
		{"closed connection", fixture.URL + "/abort", "Failed to fetch models", http.StatusBadGateway},
		{"truncated JSON response", fixture.URL + "/partial", "Failed to read response", http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draft := map[string]any{"key": "fixture-key", "baseUrl": tc.baseURL, "insecureSkipVerify": false, "proxyPreferDirect": true, "outboundNetwork": nil}
			body, err := json.Marshal(draft)
			require.NoError(t, err)
			response := imageProbeResponse(app, http.MethodPost, "/channels/0/models", string(body))
			require.Equal(t, tc.status, response.Code, response.Body.String())
			require.Contains(t, response.Body.String(), tc.message)
		})
	}
}
