package handlers

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCapabilityJobRetentionKeepsActiveJobsAndDropsStaleTerminalJobs(t *testing.T) {
	store := &capabilityTestJobStore{
		jobs: make(map[string]*CapabilityTestJob), lookupKey: make(map[string]string),
	}
	fresh := time.Now().Format(time.RFC3339Nano)
	old := time.Now().Add(-3 * time.Hour).Format(time.RFC3339Nano)
	for _, job := range []*CapabilityTestJob{
		{JobID: "running", Lifecycle: CapabilityLifecycleActive, UpdatedAt: old},
		{JobID: "pending", Lifecycle: CapabilityLifecyclePending, UpdatedAt: old},
		{JobID: "recent", Lifecycle: CapabilityLifecycleDone, UpdatedAt: fresh},
		{JobID: "expired", Lifecycle: CapabilityLifecycleDone, UpdatedAt: old},
		{JobID: "malformed", Lifecycle: CapabilityLifecycleCancelled, UpdatedAt: "malformed"},
	} {
		store.create(job)
	}
	store.bindLookupKey("active-key", "running")
	store.bindLookupKey("expired-key", "expired")
	store.gc()

	for _, jobID := range []string{"running", "pending", "recent"} {
		job, ok := store.get(jobID)
		require.True(t, ok, jobID)
		assert.Equal(t, jobID, job.JobID)
	}
	for _, jobID := range []string{"expired", "malformed"} {
		_, ok := store.get(jobID)
		assert.False(t, ok, jobID)
	}
	_, active := store.getByLookupKey("active-key")
	assert.True(t, active)
	_, expired := store.getByLookupKey("expired-key")
	assert.False(t, expired)
	recreated, reused := store.getOrCreateByLookupKey("expired-key", func() *CapabilityTestJob {
		return &CapabilityTestJob{JobID: "replacement", Lifecycle: CapabilityLifecyclePending}
	})
	assert.False(t, reused)
	assert.Equal(t, "replacement", recreated.JobID)
}

func TestCapabilityCachedResponsePreservesMixedResults(t *testing.T) {
	reason := "fixture model unavailable"
	response := CapabilityTestResponse{
		Tests: []ProtocolTestResult{
			{
				Protocol: "messages", Success: true, SuccessCount: 1, AttemptedModels: 3,
				ModelResults: []ModelTestResult{
					{Model: "ok", ActualModel: "reported-model", Success: true, StreamingSupported: true},
					{Model: "failed", Error: &reason},
					{Model: "skipped", Skipped: true},
				},
			},
			{Protocol: "chat", AttemptedModels: 1, ModelResults: []ModelTestResult{{Model: "unavailable", Error: &reason}}},
		},
		CompatibleProtocols: []string{"messages"},
	}
	job := createCapabilityJobFromResponse(0, "fixture", "messages", "claude", []string{"messages", "chat"}, time.Second, 10, response, true)
	assert.Equal(t, CapabilityRunModeCacheHit, job.RunMode)
	assert.Equal(t, CapabilityLifecycleDone, job.Lifecycle)
	assert.Equal(t, CapabilityOutcomePartial, job.Outcome)
	assert.Equal(t, []string{"messages"}, job.CompatibleProtocols)
	assert.Equal(t, CapabilityTestJobProgress{TotalModels: 4, SuccessModels: 1, FailedModels: 2, SkippedModels: 1, CompletedModels: 4}, job.Progress)
	require.Len(t, job.Tests, 2)
	require.Len(t, job.Tests[0].ModelResults, 3)
	assert.Equal(t, "reported-model", job.Tests[0].ModelResults[0].ActualModel)
	assert.True(t, job.Tests[0].ModelResults[0].StreamingSupported)
	assert.Equal(t, &reason, job.Tests[0].ModelResults[1].Reason)
	assert.Equal(t, CapabilityModelStatusSkipped, job.Tests[0].ModelResults[2].Status)
	assert.Equal(t, CapabilityOutcomeFailed, job.Tests[1].Outcome)
}

func TestCapabilityStatusUsesCurrentChannelAfterIdentityMatch(t *testing.T) {
	manager := newCapabilityManagementFixture(t, []config.UpstreamConfig{
		{ChannelUID: "fixture-historical-owner", Name: "old index", ServiceType: "claude", BaseURL: "https://old.example", APIKeys: []string{"fixture-old"}},
		{ChannelUID: "fixture-current-owner", Name: "current index", ServiceType: "claude", BaseURL: "https://current.example", APIKeys: []string{"fixture-new"}},
	})
	manager.CloseWatcher()
	owner := manager.GetConfig().Upstream[1]
	job := newCapabilityTestJob(34, "previous label", "messages", "old-provider", []string{"messages"}, time.Second, 10)
	job.IdentityKey = resolveCapabilityIdentityKey(&owner)
	require.NotEmpty(t, job.IdentityKey)
	capabilityJobs.create(job)
	app := httpbridge.NewApp()
	app.Get("/jobs/:id/:jobId", GetCapabilityTestJobStatus(manager, "messages"))
	handler := httpbridge.Handler(app)

	for _, path := range []string{"/jobs/0/" + job.JobID, "/jobs/1/unknown"} {
		resp := executeCapabilityManagementRequest(handler, http.MethodGet, path, "")
		assert.Equal(t, http.StatusNotFound, resp.Code, resp.Body.String())
	}
	invalid := executeCapabilityManagementRequest(handler, http.MethodGet, "/jobs/not-a-number/"+job.JobID, "")
	assert.Equal(t, http.StatusBadRequest, invalid.Code, invalid.Body.String())
	resp := executeCapabilityManagementRequest(handler, http.MethodGet, "/jobs/1/"+job.JobID, "")
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var result CapabilityTestJob
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &result))
	assert.Equal(t, 1, result.ChannelID)
	assert.Equal(t, owner.Name, result.ChannelName)
	assert.Equal(t, owner.ServiceType, result.SourceType)
	assert.Equal(t, job.JobID, result.JobID)
}
