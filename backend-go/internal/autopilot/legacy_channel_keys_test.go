package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestLegacyChannelAutoAddValidatesEachRouteBeforeWritingKeys(t *testing.T) {
	const baseURL = "https://shared-fixture.example.test"
	const originalKey = "fixture-existing"
	const nextKey = "fixture-candidate"
	type legacyRoute struct {
		config.UpstreamConfig
		AutoManaged bool `json:"autoManaged"`
	}
	upstream := func(kind, service string) legacyRoute {
		return legacyRoute{UpstreamConfig: config.UpstreamConfig{ChannelUID: "legacy-" + kind, Name: "legacy-" + kind,
			BaseURL: baseURL + "/v1", ServiceType: service, APIKeys: []string{originalKey}, Status: "active"}}
	}
	fixture := map[string][]legacyRoute{
		"upstream":          {upstream("messages", "claude")},
		"chatUpstream":      {upstream("chat", "openai")},
		"responsesUpstream": {upstream("responses", "responses")},
		"geminiUpstream":    {upstream("gemini", "gemini")},
		"imagesUpstream":    {upstream("images", "openai")},
		"vectorsUpstream":   {upstream("vectors", "openai")},
	}
	data, err := json.Marshal(fixture)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(path, data, 0600))
	manager, err := config.NewConfigManager(path, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Close() })

	var checked, reset []string
	reject := true
	router := setupAutoManagedRouter(&AutoManagedDeps{
		CfgManager: manager,
		VerifyChannelKey: func(_ context.Context, kind string, route config.UpstreamConfig, key string) error {
			require.Equal(t, "legacy-"+kind, route.ChannelUID)
			require.Equal(t, nextKey, key)
			checked = append(checked, kind)
			if reject && kind == "vectors" {
				return errors.New("fixture key refused")
			}
			return nil
		},
		ResetChannelMetrics: func(kind string, index int) {
			reset = append(reset, kind)
			require.Equal(t, 0, index)
			require.Contains(t, getChannelSlice(manager.GetConfig(), kind)[index].APIKeys, nextKey)
		},
	})
	handler := httpbridge.Handler(router)
	addKey := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/messages/channels/auto-add", strings.NewReader(
			`{"name":"shared fixture","baseUrls":["https://shared-fixture.example.test/"],"apiKeys":["fixture-existing","fixture-candidate","fixture-candidate"]}`))
		req.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}
	kinds := []string{"messages", "chat", "responses", "gemini", "images", "vectors"}
	rejected := addKey()
	require.Equal(t, http.StatusBadRequest, rejected.Code, rejected.Body.String())
	require.Equal(t, kinds, checked)
	require.Empty(t, reset)
	for _, kind := range kinds {
		require.Equal(t, []string{originalKey}, getChannelSlice(manager.GetConfig(), kind)[0].APIKeys, kind)
	}

	checked, reject = nil, false
	accepted := addKey()
	require.Equal(t, http.StatusOK, accepted.Code, accepted.Body.String())
	require.Equal(t, kinds, checked)
	require.Equal(t, kinds, reset)
	require.NotContains(t, accepted.Body.String(), nextKey)
	var response AutoAddResponse
	require.NoError(t, json.Unmarshal(accepted.Body.Bytes(), &response))
	require.Equal(t, "legacy-messages", response.ChannelUID)
	require.Len(t, response.Channels, len(kinds))
	for _, kind := range kinds {
		route := getChannelSlice(manager.GetConfig(), kind)[0]
		require.Equal(t, "legacy-"+kind, route.ChannelUID)
		require.False(t, route.AutoManaged, kind)
		require.Equal(t, []string{originalKey, nextKey}, route.APIKeys, kind)
	}

	checked, reset = nil, nil
	duplicate := addKey()
	require.Equal(t, http.StatusOK, duplicate.Code, duplicate.Body.String())
	require.Empty(t, checked)
	require.Empty(t, reset)
}
