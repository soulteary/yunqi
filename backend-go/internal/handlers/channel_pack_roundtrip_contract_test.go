package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestChannelPackImportsMultipleKindsAndExportsOnlyRequestedPublicConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "import-config.json")
	manager, err := config.NewConfigManager(path, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	manager.CloseWatcher()
	const adminKey = "fixture-batch-administrator"
	env := &config.EnvConfig{AdminAccessKey: adminKey, ProxyAccessKey: "fixture-proxy-only"}
	app := httpbridge.NewApp()
	app.Get("/export", ExportAllChannels(env, manager))
	app.Post("/export", ExportChannels(env, manager))
	app.Post("/preview", ImportChannels(manager))
	app.Post("/import", ImportChannelsConfirm(manager))
	app.Get("/providers", GetProviderTemplates())
	handler := httpbridge.Handler(app)
	call := func(method, path, body string, status int, headers map[string]string) []byte {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		require.Equal(t, status, res.Code, "%s %s: %s", method, path, res.Body.String())
		return res.Body.Bytes()
	}
	call(http.MethodPost, "/import", `{`, http.StatusBadRequest, nil)
	call(http.MethodPost, "/preview", `{`, http.StatusBadRequest, nil)
	call(http.MethodPost, "/preview", `{"pack":{"channels":[]}}`, http.StatusBadRequest, nil)
	call(http.MethodPost, "/preview", `{"pack":{"channels":[{"channelType":"messages","channel":{"modelImport":{"approved":[{"id":"foreign-model","upstreamId":"foreign-raw"}]}}}]}}`, http.StatusBadRequest, nil)
	kinds := []struct{ kind, service string }{{"chat", "openai"}, {"responses", "responses"}, {"gemini", "gemini"}, {"images", "openai"}, {"vectors", "openai"}}
	entries := make([]ChannelPackEntry, 0, len(kinds)+2)
	for _, tt := range kinds {
		entries = append(entries, ChannelPackEntry{ChannelType: tt.kind, Channel: config.UpstreamConfig{
			ChannelUID: "foreign-" + tt.kind, ServiceType: tt.service, BaseURLs: []string{"https://batch-" + tt.kind + ".invalid"},
			APIKeys: []string{"fixture-upstream-" + tt.kind},
		}})
	}
	preview, err := json.Marshal(ImportChannelsRequest{Pack: ChannelPack{Version: 1, Channels: entries}})
	require.NoError(t, err)
	call(http.MethodPost, "/preview", string(preview), http.StatusOK, nil)
	require.Empty(t, manager.GetConfig().ChatUpstream)
	entries = append(entries, ChannelPackEntry{ChannelType: "unknown"}, ChannelPackEntry{ChannelType: "messages", Channel: config.UpstreamConfig{
		BaseURL: "https://invalid-policy.invalid", ModelImport: &config.ModelImportState{Approved: []config.ImportedModel{{ID: "old", UpstreamID: "old-raw"}}},
	}})
	body, err := json.Marshal(ImportConfirmRequest{Pack: ChannelPack{Version: 1, Channels: entries}})
	require.NoError(t, err)
	var applied struct {
		Imported, Errors []string
		Total            int
	}
	require.NoError(t, json.Unmarshal(call(http.MethodPost, "/import", string(body), http.StatusOK, nil), &applied))
	require.Equal(t, len(entries), applied.Total)
	require.Len(t, applied.Imported, len(kinds))
	require.Len(t, applied.Errors, len(entries)-len(kinds))
	cfg := manager.GetConfig()
	for _, tt := range kinds {
		channels := getChannelsByType(cfg, tt.kind)
		require.Len(t, channels, 1, tt.kind)
		require.NotEqual(t, "foreign-"+tt.kind, channels[0].ChannelUID, tt.kind)
		require.Equal(t, "active", channels[0].Status, tt.kind)
	}
	require.Empty(t, cfg.Upstream)
	call(http.MethodPost, "/export", `{`, http.StatusBadRequest, nil)
	call(http.MethodPost, "/export", `{"channelTypes":["unsupported"]}`, http.StatusBadRequest, nil)
	call(http.MethodGet, "/export?channelTypes=unsupported", "", http.StatusBadRequest, nil)
	call(http.MethodGet, "/export?includeKeys=true", "", http.StatusForbidden, nil)
	var pack ChannelPack
	require.NoError(t, json.Unmarshal(call(http.MethodPost, "/export", `{"channelTypes":["responses"]}`, http.StatusOK, nil), &pack))
	require.Len(t, pack.Channels, 1)
	require.Equal(t, "responses", pack.Channels[0].ChannelType)
	require.Empty(t, pack.Channels[0].Channel.ChannelUID)
	require.Empty(t, pack.Channels[0].Channel.APIKeys)
	for _, headers := range []map[string]string{{"Authorization": "Bearer " + adminKey}, {"x-goog-api-key": adminKey}} {
		body := call(http.MethodGet, "/export?includeKeys=true&channelTypes=chat", "", http.StatusOK, headers)
		require.Contains(t, string(body), "fixture-upstream-chat")
		require.NotContains(t, string(body), "fixture-upstream-responses")
	}
	providers := call(http.MethodGet, "/providers", "", http.StatusOK, nil)
	var payload struct{ Providers []json.RawMessage }
	require.NoError(t, json.Unmarshal(providers, &payload))
	require.NotEmpty(t, payload.Providers)

	reloaded, err := config.NewConfigManager(path, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reloaded.Close()) })
	restored := reloaded.GetConfig()
	for _, tt := range kinds {
		channels := getChannelsByType(restored, tt.kind)
		require.Len(t, channels, 1, tt.kind)
		require.NotEmpty(t, channels[0].ChannelUID, tt.kind)
		require.NotEqual(t, "foreign-"+tt.kind, channels[0].ChannelUID, tt.kind)
	}
}
