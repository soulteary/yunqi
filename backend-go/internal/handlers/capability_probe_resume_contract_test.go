package handlers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCapabilityProbeResumeReusesOnlySuccessfulModelResults(t *testing.T) {
	models := []string{"fixture-first", "fixture-second"}
	protocols := []string{"messages", "chat"}
	const key = "fixture-probe-credential"
	type request struct {
		path, model string
		tool        bool
	}
	var requests []request
	var requestsMu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		seen := request{r.URL.Path, gjson.GetBytes(body, "model").String(), gjson.GetBytes(body, "tools.0").Exists()}
		requestsMu.Lock()
		requests = append(requests, seen)
		requestsMu.Unlock()
		if r.URL.Path == "/v1/chat/completions" || seen.tool {
			http.Error(w, "fixture provider unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"fixture answer\"}}\n\n")
	}))
	t.Cleanup(upstream.Close)

	channel := &config.UpstreamConfig{Name: "fixture", BaseURL: upstream.URL, APIKeys: []string{key}, ServiceType: "claude"}
	job := newCapabilityResumeFixtureJob(t, protocols, models)
	cached := ModelTestResult{Model: models[0], Success: true, StreamingSupported: true, TestedAt: "2026-05-01T01:00:00Z", Latency: 42}
	previous := map[string]map[string]ModelTestResult{
		"messages": {models[0]: cached},
		"chat":     {models[0]: {Model: models[0], Success: false}},
		"unknown":  {models[0]: cached},
	}
	results := runRoundRobinTests(context.Background(), channel, protocols, time.Second, 60_000, job.JobID,
		previous, models, nil, -1, "messages", key, job.JobID, nil)
	require.Len(t, results, 2)
	messages, chat := results[0], results[1]
	require.Equal(t, "messages", messages.Protocol)
	require.True(t, messages.Success)
	require.Equal(t, 2, messages.SuccessCount)
	require.Equal(t, models[0], messages.TestedModel)
	require.Equal(t, cached, messages.ModelResults[0])
	require.True(t, messages.ModelResults[1].Success)
	require.NotNil(t, messages.ModelResults[1].ToolCalls)
	require.True(t, messages.ModelResults[1].ToolCalls.Tested)
	require.False(t, messages.ModelResults[1].ToolCalls.ConfirmedUnsupported)
	require.Equal(t, http.StatusServiceUnavailable, messages.ModelResults[1].ToolCalls.StatusCode)
	require.Equal(t, "chat", chat.Protocol)
	require.False(t, chat.Success)
	require.NotNil(t, chat.Error)
	require.Equal(t, "all_models_failed", *chat.Error)
	require.Len(t, chat.ModelResults, 2)
	require.False(t, chat.ModelResults[0].Skipped)
	require.False(t, chat.ModelResults[1].Skipped)

	stored, found := capabilityJobs.get(job.JobID)
	require.True(t, found)
	require.Equal(t, CapabilityProtocolStatusCompleted, stored.Tests[0].Status)
	require.Equal(t, CapabilityProtocolStatusFailed, stored.Tests[1].Status)
	requestsMu.Lock()
	observed := append([]request(nil), requests...)
	requestsMu.Unlock()
	require.Equal(t, []request{
		{"/v1/messages", models[1], false},
		{"/v1/messages", models[1], true},
		{"/v1/chat/completions", models[0], false},
		{"/v1/chat/completions", models[1], false},
	}, observed)
}

func TestCapabilityProbeCancellationKeepsResumedEvidenceAndSkipsPendingModels(t *testing.T) {
	models := []string{"fixture-first", "fixture-second"}
	protocols := []string{"messages", "responses"}
	job := newCapabilityResumeFixtureJob(t, protocols, models)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	kept := ModelTestResult{Model: models[0], Success: true, StreamingSupported: true}
	results := runRoundRobinTests(ctx, &config.UpstreamConfig{Name: "fixture"}, protocols, time.Second, 60, job.JobID,
		map[string]map[string]ModelTestResult{"messages": {models[0]: kept}}, models, nil, -1, "messages", "fixture-key", job.JobID, nil)
	require.Len(t, results, 2)
	require.Equal(t, kept, results[0].ModelResults[0])
	require.True(t, results[0].Success)
	require.True(t, results[0].ModelResults[1].Skipped)
	require.False(t, results[1].Success)
	for i, result := range results[1].ModelResults {
		require.True(t, result.Skipped)
		require.Equal(t, models[i], result.Model)
	}
	stored, found := capabilityJobs.get(job.JobID)
	require.True(t, found)
	require.Equal(t, CapabilityModelStatusSuccess, stored.Tests[0].ModelResults[0].Status)
	require.Equal(t, CapabilityModelStatusSkipped, stored.Tests[0].ModelResults[1].Status)
	require.Len(t, stored.Tests[1].ModelResults, 2)
	for _, result := range stored.Tests[1].ModelResults {
		require.Equal(t, CapabilityModelStatusSkipped, result.Status)
		require.False(t, result.Success)
	}
}

func newCapabilityResumeFixtureJob(t *testing.T, protocols, models []string) *CapabilityTestJob {
	t.Helper()
	job := newCapabilityTestJobWithModels(-1, "fixture", "messages", "claude", protocols, time.Second, 60, models)
	capabilityJobs.create(job)
	t.Cleanup(func() {
		capabilityJobs.Lock()
		delete(capabilityJobs.jobs, job.JobID)
		capabilityJobs.Unlock()
	})
	return job
}
