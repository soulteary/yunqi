package logicalchannels

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

const logicalAdminPath = "/api/logical-channels"

func logicalChannelTestConfig(t *testing.T) *config.ConfigManager {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	require.NoError(t, os.WriteFile(cfgPath, []byte(`{"upstream":[]}`), 0o600))
	cm, err := config.NewConfigManager(cfgPath, filepath.Join(dir, "backups"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cm.Close()) })
	return cm
}

func logicalChannelTestRouter(cm *config.ConfigManager, sch *scheduler.ChannelScheduler) http.Handler {
	router := httpbridge.NewApp()
	RegisterRoutes(router.Group("/api"), cm, sch)
	return httpbridge.Handler(router)
}

func logicalAdminRequest(t *testing.T, router http.Handler, method, path, body string, status int) []byte {
	t.Helper()
	request := httptest.NewRequest(method, logicalAdminPath+path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equalf(t, status, response.Code, "%s %s: %s", method, path, response.Body.String())
	return response.Body.Bytes()
}

func TestLogicalChannelLifecycleKeepsSharedAndProtocolKeysDistinct(t *testing.T) {
	cm := logicalChannelTestConfig(t)
	messageMetrics := metrics.NewMetricsManager()
	chatMetrics := metrics.NewMetricsManager()
	t.Cleanup(messageMetrics.Stop)
	t.Cleanup(chatMetrics.Stop)
	sch := scheduler.NewChannelScheduler(cm, messageMetrics, nil, nil, chatMetrics, nil, nil, nil)
	t.Cleanup(sch.GetVectorsMetricsManager().Stop)
	t.Cleanup(sch.Stop)
	router := logicalChannelTestRouter(cm, sch)

	logicalAdminRequest(t, router, http.MethodPost, "", `{`, http.StatusBadRequest)
	logicalAdminRequest(t, router, http.MethodPost, "", `{"name":"No routes"}`, http.StatusBadRequest)
	logicalAdminRequest(t, router, http.MethodPost, "", `{"protocols":[{"kind":"unknown"}]}`, http.StatusBadRequest)
	created := logicalAdminRequest(t, router, http.MethodPost, "", `{
		"name":"Catalog", "remark":"Primary", "baseUrls":["https://primary.example.test"],
		"apiKeys":["shared-fixture"], "protocols":[
			{"kind":" Messages ","serviceType":"claude"},
			{"kind":"chat","serviceType":"openai","apiKeys":["chat-fixture"]}
		]}`, http.StatusOK)
	var logical config.LogicalChannel
	require.NoError(t, json.Unmarshal(created, &logical))
	require.NotEmpty(t, logical.LogicalChannelUID)
	require.Equal(t, config.LogicalChannelKindLLM, logical.Kind)
	require.Len(t, logical.Protocols, 2)
	channelPath := "/" + logical.LogicalChannelUID

	cfg := cm.GetConfig()
	require.Equal(t, []string{"shared-fixture"}, cfg.Upstream[0].APIKeys)
	require.Equal(t, []string{"chat-fixture"}, cfg.ChatUpstream[0].APIKeys)
	logicalAdminRequest(t, router, http.MethodGet, "/missing", "", http.StatusNotFound)
	var fetched config.LogicalChannel
	require.NoError(t, json.Unmarshal(logicalAdminRequest(t, router, http.MethodGet, channelPath, "", http.StatusOK), &fetched))
	require.Equal(t, logical.LogicalChannelUID, fetched.LogicalChannelUID)
	require.Equal(t, logical.Protocols, fetched.Protocols)
	require.Equal(t, logical.Remark, fetched.Remark)
	var listing ListResponse
	require.NoError(t, json.Unmarshal(logicalAdminRequest(t, router, http.MethodGet, "?kind=llm", "", http.StatusOK), &listing))
	require.Equal(t, []config.LogicalChannel{fetched}, listing.LogicalChannels)

	logicalAdminRequest(t, router, http.MethodPut, channelPath, "{", http.StatusBadRequest)
	logicalAdminRequest(t, router, http.MethodPut, "/missing", `{}`, http.StatusBadRequest)
	logicalAdminRequest(t, router, http.MethodPut, channelPath, `{
		"common":{"remark":"Backup","tags":["priority"]},
		"protocols":[{"kind":"chat","serviceType":"openai","apiKeys":["updated-chat"]}]
	}`, http.StatusOK)
	updated := cm.GetLogicalChannel(logical.LogicalChannelUID)
	require.Equal(t, "Backup", updated.Remark)
	require.Equal(t, []string{"priority"}, updated.Tags)
	cfg = cm.GetConfig()
	require.Equal(t, []string{"updated-chat"}, cfg.ChatUpstream[0].APIKeys)
	require.Equal(t, []string{"shared-fixture"}, cfg.Upstream[0].APIKeys)
	for _, entry := range []struct {
		upstream config.UpstreamConfig
		manager  *metrics.MetricsManager
	}{
		{cfg.Upstream[0], messageMetrics}, {cfg.ChatUpstream[0], chatMetrics},
	} {
		entry.manager.RecordSuccess(entry.upstream.BaseURL, entry.upstream.APIKeys[0], entry.upstream.ServiceType, "fixture")
	}

	deleted := logicalAdminRequest(t, router, http.MethodDelete, channelPath, "", http.StatusOK)
	var result struct {
		RemovedChannels []string `json:"removedChannels"`
	}
	require.NoError(t, json.Unmarshal(deleted, &result))
	require.ElementsMatch(t, []string{cfg.Upstream[0].ChannelUID, cfg.ChatUpstream[0].ChannelUID}, result.RemovedChannels)
	require.Nil(t, messageMetrics.GetKeyMetrics(cfg.Upstream[0].BaseURL, "shared-fixture", "claude"))
	require.Nil(t, chatMetrics.GetKeyMetrics(cfg.ChatUpstream[0].BaseURL, "updated-chat", "openai"))
	logicalAdminRequest(t, router, http.MethodDelete, channelPath, "", http.StatusNotFound)
	require.NoError(t, json.Unmarshal(logicalAdminRequest(t, router, http.MethodGet, "", "", http.StatusOK), &listing))
	require.Empty(t, listing.LogicalChannels)
}

func TestLogicalChannelDashboardReadsUsageFromTheMatchingProtocol(t *testing.T) {
	cm := logicalChannelTestConfig(t)
	messages, responses, gemini := metrics.NewMetricsManager(), metrics.NewMetricsManager(), metrics.NewMetricsManager()
	chat, images := metrics.NewMetricsManager(), metrics.NewMetricsManager()
	sch := scheduler.NewChannelScheduler(cm, messages, responses, gemini, chat, images, nil, nil)
	vectors := sch.GetVectorsMetricsManager()
	for _, manager := range []*metrics.MetricsManager{messages, responses, gemini, chat, images, vectors} {
		t.Cleanup(manager.Stop)
	}
	t.Cleanup(sch.Stop)
	router := logicalChannelTestRouter(cm, sch)

	for _, tc := range []struct {
		kind, service string
		manager       *metrics.MetricsManager
	}{
		{"messages", "claude", messages},
		{"chat", "openai", chat},
		{"responses", "responses", responses},
		{"gemini", "gemini", gemini},
		{"images", "openai", images},
		{"vectors", "openai", vectors},
	} {
		baseURL := "https://" + tc.kind + ".example.test"
		body, err := json.Marshal(CreateRequestBody{
			Name: tc.kind, BaseURLs: []string{baseURL}, APIKeys: []string{"fixture-key"},
			Protocols: []CreateRequestBodyProtocol{{Kind: tc.kind, ServiceType: tc.service}},
		})
		require.NoError(t, err)
		logicalAdminRequest(t, router, http.MethodPost, "", string(body), http.StatusOK)
		tc.manager.RecordSuccess(baseURL, "fixture-key", tc.service, "fixture-model")
	}

	for _, family := range []struct {
		query  string
		routes []string
	}{
		{"", []string{"messages", "chat", "responses", "gemini"}},
		{"?kind=images", []string{"images"}},
		{"?kind=embeddings", []string{"vectors"}},
	} {
		var dashboard struct {
			Channels []struct {
				Name   string `json:"name"`
				Routes []struct {
					Kind string `json:"kind"`
					UID  string `json:"channelUid"`
				} `json:"protocolRoutes"`
			} `json:"channels"`
			Metrics []struct {
				ChannelName  string `json:"channelName"`
				SuccessCount int    `json:"successCount"`
			} `json:"metrics"`
			Stats struct {
				Active int `json:"activeChannelCount"`
			} `json:"stats"`
			RecentActivity []json.RawMessage `json:"recentActivity"`
		}
		response := logicalAdminRequest(t, router, http.MethodGet, "/dashboard"+family.query, "", http.StatusOK)
		require.NoError(t, json.Unmarshal(response, &dashboard))
		require.Len(t, dashboard.Channels, len(family.routes))
		require.Len(t, dashboard.Metrics, len(family.routes))
		require.Len(t, dashboard.RecentActivity, len(family.routes))
		require.Equal(t, len(family.routes), dashboard.Stats.Active)
		var routes []string
		for i, channel := range dashboard.Channels {
			require.Len(t, channel.Routes, 1)
			require.NotEmpty(t, channel.Routes[0].UID)
			require.Equal(t, channel.Name, dashboard.Metrics[i].ChannelName)
			require.Equal(t, 1, dashboard.Metrics[i].SuccessCount)
			routes = append(routes, channel.Routes[0].Kind)
		}
		require.ElementsMatch(t, family.routes, routes)
	}

	withoutStats := logicalAdminRequest(t, logicalChannelTestRouter(cm, nil), http.MethodGet, "/dashboard?kind=images", "", http.StatusOK)
	var fallback struct {
		Metrics []map[string]any `json:"metrics"`
	}
	require.NoError(t, json.Unmarshal(withoutStats, &fallback))
	require.Equal(t, []map[string]any{{"channelIndex": float64(0)}}, fallback.Metrics)
}
