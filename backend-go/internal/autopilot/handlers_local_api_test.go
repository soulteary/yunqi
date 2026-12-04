package autopilot

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestTaskTemplateAPIStoresNormalizedMatches(t *testing.T) {
	app := httpbridge.NewApp()
	RegisterTaskTemplateRoutes(app.Group("/api"), newTestTemplateStore(t))
	const templates = "/api/task-templates"

	createdResponse := performJSONRequest(t, app, http.MethodPost, templates, CreateTaskTemplateRequest{
		Name:             "Summary",
		OutputMode:       OutputModeSummarize,
		MatchTaskClasses: []string{" Worker ", "worker", "", "Lightweight"},
		MatchDomains:     []string{" Coding "},
		PromptTemplate:   "Summarize {{original_content}}",
		Priority:         10,
	})
	require.Equal(t, http.StatusCreated, createdResponse.Code, createdResponse.Body.String())
	var created TaskTemplateResponse
	decodeJSONResponse(t, createdResponse, &created)
	require.NotEmpty(t, created.TemplateID)
	require.True(t, created.Enabled)
	require.Equal(t, []string{"worker", "lightweight"}, created.MatchTaskClasses)
	require.Equal(t, []string{"coding"}, created.MatchDomains)
	_, err := time.Parse(time.RFC3339, created.CreatedAt)
	require.NoError(t, err)

	endpoint := templates + "/" + created.TemplateID
	updateResponse := performJSONRequest(t, app, http.MethodPut, endpoint, map[string]any{
		"name": "Rewrite", "description": "Updated prompt", "outputMode": OutputModeRewrite,
		"matchTaskClasses": []string{" Lightweight "}, "matchDomains": []string{},
		"promptTemplate": "Rewrite {{original_content}}", "priority": 0, "enabled": false,
	})
	require.Equal(t, http.StatusOK, updateResponse.Code, updateResponse.Body.String())
	var updated TaskTemplateResponse
	decodeJSONResponse(t, updateResponse, &updated)
	require.Equal(t, created.TemplateID, updated.TemplateID)
	require.Equal(t, created.CreatedAt, updated.CreatedAt)
	require.Equal(t, "Rewrite", updated.Name)
	require.Equal(t, "Updated prompt", updated.Description)
	require.Equal(t, OutputModeRewrite, updated.OutputMode)
	require.Equal(t, "Rewrite {{original_content}}", updated.PromptTemplate)
	require.Equal(t, []string{"lightweight"}, updated.MatchTaskClasses)
	require.Empty(t, updated.MatchDomains)
	require.Zero(t, updated.Priority)
	require.False(t, updated.Enabled)

	invalidUpdate := performJSONRequest(t, app, http.MethodPut, endpoint, map[string]any{"name": ""})
	require.Equal(t, http.StatusBadRequest, invalidUpdate.Code, invalidUpdate.Body.String())
	get := performRawRequest(app, http.MethodGet, endpoint, nil)
	require.Equal(t, http.StatusOK, get.Code, get.Body.String())
	var persisted TaskTemplateResponse
	decodeJSONResponse(t, get, &persisted)
	require.Equal(t, updated, persisted)

	listResponse := performRawRequest(app, http.MethodGet, templates, nil)
	require.Equal(t, http.StatusOK, listResponse.Code, listResponse.Body.String())
	var list TaskTemplatesResponse
	decodeJSONResponse(t, listResponse, &list)
	require.Equal(t, 1, list.Total)
	require.Equal(t, []TaskTemplateResponse{updated}, list.Templates)

	deleted := performRawRequest(app, http.MethodDelete, endpoint, nil)
	require.Equal(t, http.StatusOK, deleted.Code, deleted.Body.String())
	require.Equal(t, http.StatusNotFound, performRawRequest(app, http.MethodGet, endpoint, nil).Code)
}

func TestTaskTemplateAPIRejectsInvalidRequests(t *testing.T) {
	app := httpbridge.NewApp()
	RegisterTaskTemplateRoutes(app.Group("/api"), newTestTemplateStore(t))
	const templates = "/api/task-templates"

	for _, tt := range []struct {
		name, method, path, body string
		wantStatus               int
	}{
		{"malformed create", http.MethodPost, templates, "{", http.StatusBadRequest},
		{"unsupported output mode", http.MethodPost, templates, `{"name":"Template","outputMode":"invalid","promptTemplate":"{{original_content}}"}`, http.StatusBadRequest},
		{"unknown update id", http.MethodPut, templates + "/missing", `{"name":"Changed"}`, http.StatusNotFound},
		{"unknown delete id", http.MethodDelete, templates + "/missing", "", http.StatusNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := performRawRequest(app, tt.method, tt.path, []byte(tt.body))
			require.Equal(t, tt.wantStatus, response.Code, response.Body.String())
			var body map[string]string
			decodeJSONResponse(t, response, &body)
			require.NotEmpty(t, body["error"])
		})
	}
}

func TestLocalRuntimeAPIRecordsProbeOutcome(t *testing.T) {
	var unavailable atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/tags" {
			http.NotFound(w, r)
			return
		}
		if unavailable.Load() {
			http.Error(w, "backend unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"models":[{"name":"qwen2:7b"}]}`)
	}))
	t.Cleanup(upstream.Close)

	app := httpbridge.NewApp()
	RegisterLocalRuntimeRoutes(app.Group("/api"), newTestLocalRuntimeStore(t))
	const runtimes = "/api/local-runtimes"

	response := performJSONRequest(t, app, http.MethodPost, runtimes, CreateLocalRuntimeRequest{
		Name: "Test runtime", RuntimeType: RuntimeTypeOllama, BaseURL: upstream.URL,
		ContextTokens: 8192, SupportsTools: true, SupportsVision: true,
		SupportsReasoning: true, TokensPerSecond: 20, TimeoutMs: 2000,
	})
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	var created LocalRuntimeResponse
	decodeJSONResponse(t, response, &created)
	require.NotEmpty(t, created.RuntimeUID)
	require.Equal(t, LocalRuntimeUnknown, created.Status)
	require.Equal(t, upstream.URL, created.BaseURL)
	require.Equal(t, 8192, created.ContextTokens)
	require.True(t, created.SupportsTools)
	require.True(t, created.SupportsVision)
	require.True(t, created.SupportsReasoning)
	require.Equal(t, 20.0, created.TokensPerSecond)
	require.Equal(t, 2000, created.TimeoutMs)
	require.Empty(t, created.LastProbeAt)

	endpoint := runtimes + "/" + created.RuntimeUID
	for _, tt := range []struct {
		name        string
		unavailable bool
		status      LocalRuntimeStatus
	}{
		{"models discovered", false, LocalRuntimeHealthy},
		{"upstream failed", true, LocalRuntimeUnavailable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			unavailable.Store(tt.unavailable)
			probeResponse := performRawRequest(app, http.MethodPost, endpoint+"/probe", nil)
			require.Equal(t, http.StatusOK, probeResponse.Code, probeResponse.Body.String())
			var probed ProbeResultResponse
			decodeJSONResponse(t, probeResponse, &probed)
			require.Equal(t, created.RuntimeUID, probed.RuntimeUID)
			require.Equal(t, tt.status, probed.Status)
			_, err := time.Parse(time.RFC3339, probed.LastProbeAt)
			require.NoError(t, err)
			if tt.unavailable {
				require.NotEmpty(t, probed.Error)
			} else {
				require.Empty(t, probed.Error)
				require.Equal(t, []string{"qwen2:7b"}, probed.DiscoveredModels)
			}

			getResponse := performRawRequest(app, http.MethodGet, endpoint, nil)
			require.Equal(t, http.StatusOK, getResponse.Code, getResponse.Body.String())
			var persisted LocalRuntimeResponse
			decodeJSONResponse(t, getResponse, &persisted)
			require.Equal(t, probed.Status, persisted.Status)
			require.Equal(t, probed.LastProbeAt, persisted.LastProbeAt)
			require.Equal(t, probed.DiscoveredModels, persisted.DiscoveredModels)
		})
	}

	listResponse := performRawRequest(app, http.MethodGet, runtimes, nil)
	require.Equal(t, http.StatusOK, listResponse.Code, listResponse.Body.String())
	var list LocalRuntimesResponse
	decodeJSONResponse(t, listResponse, &list)
	require.Equal(t, 1, list.Total)
	require.Len(t, list.Runtimes, 1)
	require.Equal(t, created.RuntimeUID, list.Runtimes[0].RuntimeUID)
	require.Equal(t, LocalRuntimeUnavailable, list.Runtimes[0].Status)
	require.Equal(t, http.StatusOK, performRawRequest(app, http.MethodDelete, endpoint, nil).Code)
	require.Equal(t, http.StatusNotFound, performRawRequest(app, http.MethodGet, endpoint, nil).Code)
}

func TestLocalRuntimeAPIRejectsInvalidRequests(t *testing.T) {
	app := httpbridge.NewApp()
	RegisterLocalRuntimeRoutes(app.Group("/api"), newTestLocalRuntimeStore(t))
	const runtimes = "/api/local-runtimes"

	for _, tt := range []struct {
		name, method, path, body string
		wantStatus               int
	}{
		{"malformed create", http.MethodPost, runtimes, "{", http.StatusBadRequest},
		{"unsupported runtime type", http.MethodPost, runtimes, `{"name":"Runtime","runtimeType":"invalid","baseUrl":"https://runtime.example.test"}`, http.StatusBadRequest},
		{"unknown probe id", http.MethodPost, runtimes + "/missing/probe", "", http.StatusNotFound},
		{"unknown delete id", http.MethodDelete, runtimes + "/missing", "", http.StatusNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := performRawRequest(app, tt.method, tt.path, []byte(tt.body))
			require.Equal(t, tt.wantStatus, response.Code, response.Body.String())
			var body map[string]string
			decodeJSONResponse(t, response, &body)
			require.NotEmpty(t, body["error"])
		})
	}
}
