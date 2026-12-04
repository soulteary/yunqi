package autopilot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/middleware"
)

func TestCallerQuoteUsesThePriceFromTheEntryKeysAllowedChannel(t *testing.T) {
	cfg := baseTestConfig()
	cfg.Upstream = cfg.Upstream[:2]
	cfg.Upstream[0].ChannelUID = "quote-first-channel"
	cfg.Upstream[1].ChannelUID = "quote-allowed-channel"
	for i, unitPrice := range []float64{1, 4} {
		price := unitPrice
		cfg.Upstream[i].ModelCapabilities = map[string]config.UpstreamModelCapability{
			"quote-fixture-model": {
				ContextWindowTokens: 2_000_000, MaxOutputTokens: 600_000,
				Pricing: &config.ModelPricing{InputCacheMissPrice: &price, OutputPrice: &price},
			},
		}
	}
	scheduler, manager, cleanup := createTestScheduler(t, cfg)
	t.Cleanup(cleanup)
	handler := scopedQuoteRoute(CallerQuoteHandler(manager, scheduler), "quote-allowed-channel")

	explicit := requestScopedCallerQuote(t, handler, `{
		"channelKind":"messages","inputTokens":1000000,
		"body":{"model":"quote-fixture-model","max_tokens":500000}
	}`, http.StatusOK)
	if explicit.Model != "quote-fixture-model" || explicit.InputSource != "explicit" ||
		explicit.InputTokens != 1_000_000 || explicit.OutputTokens != 500_000 ||
		!explicit.PricingComplete || explicit.EstimatedCost != 6 || !explicit.QuoteOnly {
		t.Errorf("scoped caller quote = %+v, want the permitted channel's price", explicit)
	}

	estimated := requestScopedCallerQuote(t, handler, `{
		"channelKind":"messages","body":{"model":"quote-fixture-model","max_tokens":256,
		"messages":[{"role":"user","content":"Summarize these two sentences."}]}
	}`, http.StatusOK)
	if estimated.InputSource != "body_estimate" || estimated.InputTokens <= 0 ||
		estimated.OutputTokens != 256 || !estimated.PricingComplete {
		t.Errorf("body-based quote = %+v", estimated)
	}
}

func TestCallerQuoteReportsMissingModelsAndUnavailableScopedRoutes(t *testing.T) {
	cfg := baseTestConfig()
	cfg.Upstream[0].ChannelUID = "quote-available-channel"
	scheduler, manager, cleanup := createTestScheduler(t, cfg)
	t.Cleanup(cleanup)
	handler := scopedQuoteRoute(CallerQuoteHandler(manager, scheduler), "quote-unavailable-channel")
	cases := []struct {
		body, errorMessage string
		status             int
	}{
		{`{"channelKind":"messages","body":{}}`, "model_required", http.StatusBadRequest},
		{`{"channelKind":"messages","model":"other-model"}`, "", http.StatusForbidden},
		{`{"channelKind":"messages","model":"quote-fixture-model"}`, "no_eligible_route", http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		result := requestScopedCallerQuote(t, handler, tc.body, tc.status)
		if result.Error == "" || tc.errorMessage != "" && result.Error != tc.errorMessage {
			t.Errorf("quote error = %q, want %q for %s", result.Error, tc.errorMessage, tc.body)
		}
	}
}

func scopedQuoteRoute(quote fiber.Handler, channelUID string) http.Handler {
	env := &config.EnvConfig{ManagedProxyKeyLookup: func(key string) (config.EntryKey, bool) {
		return config.EntryKey{
			ID: "fixture-entry", PrincipalID: "fixture-operator", Models: []string{"quote-fixture-model"},
			ChannelUIDs: []string{channelUID},
		}, key == "fixture-entry-scoped"
	}}
	app := httpbridge.NewApp()
	app.Post("/v1/quote", middleware.ProxyAuthMiddleware(env), quote)
	return httpbridge.Handler(app)
}

type scopedCallerQuoteResponse struct {
	Model           string  `json:"model"`
	InputSource     string  `json:"inputBudgetSource"`
	InputTokens     int64   `json:"inputTokens"`
	OutputTokens    int64   `json:"outputTokens"`
	PricingComplete bool    `json:"pricingComplete"`
	EstimatedCost   float64 `json:"estimatedCost"`
	QuoteOnly       bool    `json:"quoteOnly"`
	Error           string  `json:"error"`
}

func requestScopedCallerQuote(t *testing.T, handler http.Handler, body string, status int) scopedCallerQuoteResponse {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/v1/quote", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer fixture-entry-scoped")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != status {
		t.Fatalf("quote status=%d, want %d: %s", response.Code, status, response.Body)
	}
	var result scopedCallerQuoteResponse
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}
