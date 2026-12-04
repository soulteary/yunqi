package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestCapabilityManagementValidatesChannelsAndCatalogBeforeStartingJobs(t *testing.T) {
	var catalogCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		catalogCalls.Add(1)
		if r.URL.Path != "/v1/models" {
			t.Errorf("catalog validation unexpectedly sent %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(server.Close)
	manager := newCapabilityManagementFixture(t, []config.UpstreamConfig{
		{Name: "catalog", BaseURL: server.URL, ServiceType: "claude", APIKeys: []string{"fixture-catalog-key"}},
		{Name: "no key", BaseURL: server.URL, ServiceType: "claude", APIKeys: []string{}},
	})
	app := httpbridge.NewApp()
	app.Post("/capability/:id", TestChannelCapability(manager, nil, "messages"))
	app.Post("/unsupported/:id", TestChannelCapability(manager, nil, "fixture-invalid-kind"))
	app.Get("/snapshot/:id", GetCapabilitySnapshot(manager, "messages"))
	app.Get("/compat/:id", DiagnoseChannelCompat(manager, "messages"))
	handler := httpbridge.Handler(app)
	for _, tc := range []struct {
		name, method, path, body, message string
		status                            int
	}{
		{"invalid id", "POST", "/capability/NaN", `{}`, "Invalid channel ID", 400},
		{"missing channel", "POST", "/capability/93", `{}`, "channel not found", 404},
		{"unsupported source", "POST", "/unsupported/0", `{}`, "invalid channel kind", 400},
		{"broken input", "POST", "/capability/0", `{`, "Invalid request body", 400},
		{"missing snapshot channel", "GET", "/snapshot/93", "", "channel not found", 404},
		{"invalid snapshot ID", "GET", "/snapshot/NaN", "", "Invalid channel ID", 400},
		{"missing compat credentials", "GET", "/compat/1", "", "no_api_key", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := executeCapabilityManagementRequest(handler, tc.method, tc.path, tc.body)
			require.Equal(t, tc.status, r.Code, r.Body.String())
			require.Contains(t, r.Body.String(), tc.message)
		})
	}
	require.Zero(t, catalogCalls.Load())

	failed := executeCapabilityManagementRequest(handler, "POST", "/capability/0", `{"useChannelModels":true,"timeout":1000,"rpm":80}`)
	require.Equal(t, http.StatusBadRequest, failed.Code, failed.Body.String())
	require.Contains(t, failed.Body.String(), "HTTP 502")
	require.EqualValues(t, 1, catalogCalls.Load())

	missing := executeCapabilityManagementRequest(handler, "POST", "/capability/1", `{"timeout":1000,"rpm":80}`)
	require.Equal(t, http.StatusOK, missing.Code, missing.Body.String())
	var response struct{ Job CapabilityTestJob }
	require.NoError(t, json.Unmarshal(missing.Body.Bytes(), &response))
	require.Equal(t, CapabilityLifecycleDone, response.Job.Lifecycle)
	require.Equal(t, CapabilityOutcomeFailed, response.Job.Outcome)
	require.Equal(t, 60, response.Job.EffectiveRPM)
	require.Equal(t, 1000, response.Job.TimeoutMilliseconds)
	require.NotNil(t, response.Job.Error)
	require.Equal(t, "no_api_key", *response.Job.Error)
	require.EqualValues(t, 1, catalogCalls.Load())
}

func TestCapabilityJobOwnerCanInspectAndCancelRemovedChannel(t *testing.T) {
	manager := newCapabilityManagementFixture(t, nil)
	app := httpbridge.NewApp()
	app.Get("/messages/:id/:jobId", GetCapabilityTestJobStatus(manager, "messages"))
	app.Post("/messages/:id/:jobId/cancel", CancelCapabilityTestJob(manager, "messages"))
	app.Post("/messages/:id/:jobId/retry", RetryCapabilityTestModel(manager, nil, "messages"))
	app.Get("/chat/:id/:jobId", GetCapabilityTestJobStatus(manager, "chat"))
	handler := httpbridge.Handler(app)
	job := newCapabilityTestJob(94, "removed fixture", "messages", "claude", []string{"messages"}, time.Second, 15)
	job.Status = CapabilityJobStatusRunning
	job.Lifecycle = CapabilityLifecycleActive
	job.Tests[0].ModelResults = []CapabilityModelJobResult{
		{Model: "running-fixture", Status: CapabilityModelStatusRunning, Lifecycle: CapabilityLifecycleActive},
		{Model: "queued-fixture", Status: CapabilityModelStatusQueued, Lifecycle: CapabilityLifecyclePending},
	}
	capabilityJobs.create(job)

	for _, path := range []string{"/messages/95/", "/chat/94/"} {
		result := executeCapabilityManagementRequest(handler, "GET", path+job.JobID, "")
		require.Equal(t, http.StatusNotFound, result.Code, result.Body.String())
	}
	wrongOwner := executeCapabilityManagementRequest(handler, "POST", "/messages/95/"+job.JobID+"/cancel", `{}`)
	require.Equal(t, http.StatusNotFound, wrongOwner.Code, wrongOwner.Body.String())
	base := "/messages/94/" + job.JobID
	found := executeCapabilityManagementRequest(handler, "GET", base, "")
	require.Equal(t, http.StatusOK, found.Code, found.Body.String())
	require.Contains(t, found.Body.String(), "removed fixture")
	cancelled := executeCapabilityManagementRequest(handler, "POST", base+"/cancel", `{}`)
	require.Equal(t, http.StatusOK, cancelled.Code, cancelled.Body.String())
	stored, ok := capabilityJobs.get(job.JobID)
	require.True(t, ok)
	require.Equal(t, CapabilityLifecycleCancelled, stored.Lifecycle)
	require.Equal(t, CapabilityOutcomeCancelled, stored.Tests[0].ModelResults[0].Outcome)
	require.Equal(t, "not_run", *stored.Tests[0].ModelResults[1].Reason)
	retry := executeCapabilityManagementRequest(handler, "POST", base+"/retry", `{"protocol":"messages","model":"running-fixture"}`)
	require.Equal(t, http.StatusBadRequest, retry.Code, retry.Body.String())
	require.Contains(t, retry.Body.String(), "channel not found")
	again := executeCapabilityManagementRequest(handler, "POST", base+"/cancel", `{}`)
	require.Equal(t, http.StatusConflict, again.Code, again.Body.String())
}

func newCapabilityManagementFixture(t *testing.T, channels []config.UpstreamConfig) *config.ConfigManager {
	t.Helper()
	data, err := json.Marshal(config.Config{Upstream: channels})
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(path, data, 0600))
	manager, err := config.NewConfigManager(path, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	manager.CloseWatcher()
	return manager
}

func executeCapabilityManagementRequest(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder
}
