package autopilot

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/middleware"
	"github.com/soulteary/yunqi/internal/routingeval"
	"github.com/stretchr/testify/require"
)

func evaluationLifecycleHandler(t *testing.T, store *ABTestStore) http.Handler {
	t.Helper()
	app := httpbridge.NewApp()
	group := app.Group("/api", func(c fiber.Ctx) error {
		middleware.SetAdminPrincipal(c, middleware.AdminPrincipal{ID: "fixture-admin", Role: "admin"})
		return c.Next()
	})
	RegisterRoutingEvaluationRoutes(group, store)
	return httpbridge.Handler(app)
}

func evaluationLifecycleRequest(handler http.Handler, method, path string, body io.Reader) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "/api/autopilot/evaluations"+path, body)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestRoutingEvaluationLifecycleListAndMissingDatasetKeepDistinctReplies(t *testing.T) {
	db := newTestDB(t)
	store, err := NewABTestStoreWithDB(db)
	require.NoError(t, err)
	handler := evaluationLifecycleHandler(t, store)

	list := evaluationLifecycleRequest(handler, http.MethodGet, "", nil)
	require.Equal(t, http.StatusOK, list.Code)
	require.JSONEq(t, fmt.Sprintf(`{"runs":[],"retentionLimit":%d}`, routingeval.RetentionLimit), list.Body.String())
	missing := evaluationLifecycleRequest(handler, http.MethodGet, "/fixture-unknown/dataset", nil)
	require.Equal(t, http.StatusNotFound, missing.Code)
	require.JSONEq(t, `{"error":"evaluation_not_found"}`, missing.Body.String())

	for _, payload := range [][]byte{[]byte(`{"version":1}`), bytes.Repeat([]byte(" "), 4<<20+1)} {
		invalid := evaluationLifecycleRequest(handler, http.MethodPost, "", bytes.NewReader(payload))
		require.Equal(t, http.StatusBadRequest, invalid.Code)
		require.JSONEq(t, `{"error":"invalid_evaluation_dataset"}`, invalid.Body.String())
	}
	list = evaluationLifecycleRequest(handler, http.MethodGet, "", nil)
	require.Equal(t, http.StatusOK, list.Code)
	require.JSONEq(t, fmt.Sprintf(`{"runs":[],"retentionLimit":%d}`, routingeval.RetentionLimit), list.Body.String())
}

func TestRoutingEvaluationLifecycleReportsUnavailablePersistence(t *testing.T) {
	unconfigured := evaluationLifecycleHandler(t, nil)
	result := evaluationLifecycleRequest(unconfigured, http.MethodGet, "", nil)
	require.Equal(t, http.StatusServiceUnavailable, result.Code)
	require.JSONEq(t, `{"error":"evaluation_persistence_unavailable"}`, result.Body.String())

	db := newTestDB(t)
	store, err := NewABTestStoreWithDB(db)
	require.NoError(t, err)
	handler := evaluationLifecycleHandler(t, store)
	require.NoError(t, db.Close())

	const failure = `{"error":"evaluation_persistence_unavailable"}`
	for _, path := range []string{"", "/" + strings.Repeat("a", 64) + "/dataset"} {
		result = evaluationLifecycleRequest(handler, http.MethodGet, path, nil)
		require.Equal(t, http.StatusServiceUnavailable, result.Code)
		require.JSONEq(t, failure, result.Body.String())
	}
	dataset := fmt.Sprintf(`{"version":1,"baselineVersion":"before","candidateVersion":"after","fixtureSha256":"%s","graderVersion":"fixture","evidenceSource":"offline_paired","cases":[{"id":"fixture-case","stratum":"coding","baseline":{"quality":1,"costUsd":0.1,"latencyMs":50,"retries":0,"success":true},"candidate":{"quality":1,"costUsd":0.1,"latencyMs":50,"retries":0,"success":true}}]}`, strings.Repeat("a", 64))
	result = evaluationLifecycleRequest(handler, http.MethodPost, "", strings.NewReader(dataset))
	require.Equal(t, http.StatusServiceUnavailable, result.Code)
	require.JSONEq(t, failure, result.Body.String())
}
