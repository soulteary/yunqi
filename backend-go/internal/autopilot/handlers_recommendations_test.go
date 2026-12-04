package autopilot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/httpbridge"
)

func TestRecommendationsRouteReturnsAnEmptyArrayBeforeUsageCollection(t *testing.T) {
	app := httpbridge.NewApp()
	RegisterRecommendationRoutes(app.Group("/api"), &Manager{})

	result := requestRecommendations(t, app, "")
	if result.ProxyKeyMask != "" || result.Recommendations == nil || len(result.Recommendations) != 0 {
		t.Fatalf("empty recommendations response = %+v", result)
	}
}

func TestRecommendationsRouteUsesActiveHealthyChannelsAndTheRequestedWindow(t *testing.T) {
	db := newTestDB(t)
	endpoints, err := NewProfileStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	models, err := NewModelProfileStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}

	current := newTestProfile("endpoint-current", "current", "chat", "https://current.example.com")
	current.QualityTier, current.StabilityTier = QualityTierLow, StabilityTierUnstable
	healthy := newTestProfile("endpoint-healthy", "healthy", "chat", "https://healthy.example.com")
	healthy.QualityTier = QualityTierPremium
	unavailable := newTestProfile("endpoint-unavailable", "unavailable", "chat", "https://unavailable.example.com")
	unavailable.QualityTier, unavailable.HealthState = QualityTierPremium, HealthStateDead
	historical := newTestProfile("endpoint-historical", "historical", "chat", "https://historical.example.com")
	historical.QualityTier = QualityTierPremium
	for _, endpoint := range []*KeyEndpointProfile{current, healthy, unavailable, historical} {
		if err := endpoints.Upsert(endpoint); err != nil {
			t.Fatal(err)
		}
	}
	endpoints.ReplaceActiveEndpointUIDs(map[string]struct{}{
		current.EndpointUID: {}, healthy.EndpointUID: {}, unavailable.EndpointUID: {},
	})
	for _, fixture := range []struct {
		channel  *KeyEndpointProfile
		strength float64
	}{{healthy, 0.8}, {unavailable, 1}, {historical, 1}} {
		if err := models.Upsert(&ModelProfile{
			ChannelUID:          fixture.channel.ChannelUID,
			ChannelKind:         fixture.channel.ChannelKind,
			MetricsKey:          fixture.channel.MetricsKey,
			ModelID:             "model",
			TaskDomainStrengths: map[TaskDomain]float64{TaskDomainCoding: fixture.strength},
		}); err != nil {
			t.Fatal(err)
		}
	}

	today := time.Date(2026, time.January, 18, 12, 0, 0, 0, time.UTC)
	now := today.AddDate(0, 0, -3)
	usage := NewUsagePatternAccumulator(30)
	usage.nowFunc = func() time.Time { return now }
	usage.RecordUsage("mask-older", TaskDomainCoding, current.ChannelUID)
	now = today
	usage.RecordUsage("mask-recent", TaskDomainCoding, current.ChannelUID)

	app := httpbridge.NewApp()
	manager := &Manager{store: endpoints, modelProfileStore: models, usagePatternAccumulator: usage}
	RegisterRecommendationRoutes(app.Group("/api"), manager)

	cases := []struct {
		name       string
		query      string
		echoedMask string
		wantMasks  []string
	}{
		{"invalid window uses the default", "?windowDays=invalid", "", []string{"mask-older", "mask-recent"}},
		{"recent activity within one day", "?windowDays=1", "", []string{"mask-recent"}},
		{"specific mask", "?proxyKeyMask=mask-older&windowDays=5", "mask-older", []string{"mask-older"}},
		{"specific mask outside window", "?proxyKeyMask=mask-older&windowDays=1", "mask-older", []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := requestRecommendations(t, app, tc.query)
			if result.ProxyKeyMask != tc.echoedMask || result.Recommendations == nil {
				t.Fatalf("recommendations response = %+v, want mask %q and an array", result, tc.echoedMask)
			}
			var masks []string
			for _, recommendation := range result.Recommendations {
				masks = append(masks, recommendation.ProxyKeyMask)
				checkHealthyRecommendation(t, recommendation)
			}
			slices.Sort(masks)
			if !slices.Equal(masks, tc.wantMasks) {
				t.Errorf("recommendation masks = %v, want %v", masks, tc.wantMasks)
			}
		})
	}
}

func checkHealthyRecommendation(t *testing.T, recommendation ChannelRecommendation) {
	t.Helper()
	if recommendation.CurrentChannelUID != "current" || recommendation.RecommendedChannelUID != "healthy" ||
		recommendation.Domain != TaskDomainCoding || recommendation.DomainUsageCount != 1 {
		t.Errorf("unexpected recommendation: %+v", recommendation)
	}
	if recommendation.RecommendedScore < 0.89 || recommendation.RecommendedScore > 0.91 {
		t.Errorf("recommendation score = %f, want approximately 0.90 including model strength", recommendation.RecommendedScore)
	}
}

func requestRecommendations(t *testing.T, app *fiber.App, query string) RecommendationsResponse {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/autopilot/recommendations"+query, nil)
	response := httptest.NewRecorder()
	httpbridge.Handler(app).ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("recommendations status=%d content type=%q", response.Code, response.Header().Get("Content-Type"))
	}
	var result RecommendationsResponse
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}
