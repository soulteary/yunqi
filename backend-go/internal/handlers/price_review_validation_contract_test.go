package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/middleware"
	"github.com/soulteary/yunqi/internal/presetstore"
	"github.com/stretchr/testify/require"
)

func TestPriceReviewRejectsInvalidRequestsAndUnavailableRollback(t *testing.T) {
	updater := presetstore.NewPresetUpdater(presetstore.NewPresetStore(nil), presetstore.UpdaterConfig{CacheDir: t.TempDir()})
	app := httpbridge.NewApp()
	app.Use(func(c fiber.Ctx) error {
		middleware.SetAdminPrincipal(c, middleware.AdminPrincipal{ID: "fixture-admin", Role: "admin"})
		return c.Next()
	})
	app.Get("/state", PriceReview(updater, "state"))
	app.Post("/approve", PriceReview(updater, "approve"))
	app.Post("/rollback", PriceReview(updater, "rollback"))
	app.Post("/unsupported", PriceReview(updater, "unsupported"))
	app.Post("/unavailable", PriceReview(nil, "check"))
	handler := httpbridge.Handler(app)
	before := updater.PriceReviewState()
	for _, tt := range []struct {
		path, body, message string
		status              int
	}{
		{"/approve", strings.Repeat("x", 4097), "invalid price review request", http.StatusBadRequest},
		{"/approve", `{`, "invalid price review JSON", http.StatusBadRequest},
		{"/approve", `{}`, "reviewId is required", http.StatusBadRequest},
		{"/rollback", `{"bundleHash":"bad-length"}`, "bundleHash is required", http.StatusBadRequest},
		{"/rollback", `{"bundleHash":"` + strings.Repeat("a", 64) + `"}`, "price_rollback_unavailable", http.StatusNotFound},
		{"/unsupported", `{}`, "unsupported price review operation", http.StatusBadRequest},
		{"/unavailable", `{}`, "preset updater is unavailable", http.StatusServiceUnavailable},
	} {
		t.Run(tt.message, func(t *testing.T) {
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body)))
			require.Equal(t, tt.status, res.Code, res.Body.String())
			require.Equal(t, "no-store", res.Header().Get("Cache-Control"))
			var result struct {
				Error     string
				Persisted bool
			}
			require.NoError(t, json.Unmarshal(res.Body.Bytes(), &result))
			require.Equal(t, tt.message, result.Error)
			require.False(t, result.Persisted)
			require.Equal(t, before, updater.PriceReviewState())
		})
	}
}
