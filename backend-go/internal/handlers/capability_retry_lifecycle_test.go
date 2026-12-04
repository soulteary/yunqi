package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/stretchr/testify/require"
)

func TestCapabilityRetryTransitionsFromFailedThroughRunningToSuccess(t *testing.T) {
	const model = "claude-test"
	const key = "fixture-key"
	requested := make(chan string, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		var body struct {
			Model string
		}
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			http.Error(w, "invalid fixture request", http.StatusBadRequest)
			return
		}
		select {
		case requested <- body.Model:
		case <-request.Context().Done():
			return
		}
		select {
		case <-release:
		case <-request.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"ready\"}}\n\n")
	}))
	defer server.Close()
	defer unblock()

	filename := filepath.Join(t.TempDir(), "config.json")
	data, err := json.Marshal(config.Config{Upstream: []config.UpstreamConfig{
		{ChannelUID: "capability-retry-fixture", BaseURL: server.URL, ServiceType: "claude", APIKeys: []string{key}},
	}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filename, data, 0600))
	manager, err := config.NewConfigManager(filename, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Close() })
	channel := manager.GetConfig().Upstream[0]

	job := newCapabilityTestJob(0, channel.Name, "messages", "claude", []string{"messages"}, 5*time.Second, 100)
	job.Status = CapabilityJobStatusCompleted
	job.Lifecycle = CapabilityLifecycleDone
	job.Outcome = CapabilityOutcomeFailed
	job.Tests[0].ModelResults = []CapabilityModelJobResult{
		{Model: model, Status: CapabilityModelStatusFailed, Lifecycle: CapabilityLifecycleDone, Outcome: CapabilityOutcomeFailed},
	}
	capabilityJobs.create(job)

	logs := metrics.NewChannelLogStore()
	app := httpbridge.NewApp()
	app.Post("/channels/:id/capability-test/:jobId/retry", RetryCapabilityTestModel(manager, logs, "messages"))
	app.Get("/channels/:id/capability-test/:jobId", GetCapabilityTestJobStatus(manager, "messages"))
	handler := httpbridge.Handler(app)
	endpoint := "/channels/0/capability-test/" + job.JobID

	retry := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, endpoint+"/retry", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	require.Equal(t, http.StatusBadRequest, retry(`{"protocol":"messages"}`).Code)
	require.Equal(t, http.StatusNotFound, retry(`{"protocol":"responses","model":"claude-test"}`).Code)
	accepted := retry(`{"protocol":"messages","model":"claude-test"}`)
	require.Equal(t, http.StatusOK, accepted.Code, accepted.Body.String())
	require.JSONEq(t, `{"status":"accepted"}`, accepted.Body.String())
	select {
	case sent := <-requested:
		require.Equal(t, model, sent)
	case <-time.After(3 * time.Second):
		t.Fatal("accepted retry never reached the fixture upstream")
	}
	require.Equal(t, http.StatusConflict, retry(`{"protocol":"messages","model":"claude-test"}`).Code)

	unblock()
	require.Eventually(t, func() bool {
		current, ok := capabilityJobs.get(job.JobID)
		return ok && current.Tests[0].TestedAt != "" && current.Lifecycle == CapabilityLifecycleDone
	}, 3*time.Second, 5*time.Millisecond, "retry did not finish its job update")

	status := httptest.NewRecorder()
	handler.ServeHTTP(status, httptest.NewRequest(http.MethodGet, endpoint, nil))
	require.Equal(t, http.StatusOK, status.Code, status.Body.String())
	var completed CapabilityTestJob
	require.NoError(t, json.Unmarshal(status.Body.Bytes(), &completed))
	require.Equal(t, CapabilityOutcomeSuccess, completed.Outcome)
	require.Equal(t, channel.Name, completed.ChannelName)
	require.Len(t, completed.Tests[0].ModelResults, 1)
	require.Equal(t, CapabilityModelStatusSuccess, completed.Tests[0].ModelResults[0].Status)
	entries := logs.Get(metrics.GenerateMetricsIdentityKey(server.URL, key, "claude"))
	require.Len(t, entries, 1)
	require.Equal(t, metrics.RequestSourceCapabilityTest, entries[0].RequestSource)
	require.True(t, entries[0].Success)
}
