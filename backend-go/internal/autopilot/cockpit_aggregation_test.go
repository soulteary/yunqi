package autopilot

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestCockpitOverviewCombinesPersistedOperationalState(t *testing.T) {
	mgr := newTestManagerForCoverage(t)
	db := mgr.ProfileStore().DB()
	subscriptions, err := NewSubscriptionStoreWithDB(db)
	require.NoError(t, err)
	mgr.subscriptionStore = subscriptions
	t.Cleanup(func() { require.NoError(t, subscriptions.Close()) })
	runtimes, err := NewLocalRuntimeStoreWithDB(db)
	require.NoError(t, err)
	mgr.localRuntimeStore = runtimes
	t.Cleanup(func() { require.NoError(t, runtimes.Close()) })
	intents, err := NewManualIntentStoreWithDB(db)
	require.NoError(t, err)
	mgr.manualIntentStore = intents
	t.Cleanup(func() { require.NoError(t, intents.Close()) })

	for _, subscription := range []*SubscriptionProfile{
		{SubscriptionUID: "fixture-usd-1", Currency: "USD", Balance: 8, BillingMode: "official_api", OriginTier: "official"},
		{SubscriptionUID: "fixture-usd-2", Currency: "USD", Balance: 5, BillingMode: "official_api", OriginTier: "official"},
		{SubscriptionUID: "fixture-unclassified", Balance: 3},
	} {
		require.NoError(t, subscriptions.Create(subscription))
	}
	require.NoError(t, runtimes.Upsert(&LocalModelRuntimeProfile{
		RuntimeUID: "runtime-online", RuntimeType: RuntimeTypeOllama, Status: LocalRuntimeHealthy,
		DiscoveredModels: []string{"fixture-a", "fixture-b"},
	}))
	require.NoError(t, runtimes.Upsert(&LocalModelRuntimeProfile{RuntimeUID: "runtime-unclassified", RuntimeType: RuntimeTypeLMStudio}))
	require.NoError(t, intents.Create(&ManualRoutingIntent{
		IntentUID: "intent-active", IntentType: IntentTypeChannelTrial, ChannelKind: "chat",
		ChannelUID: "fixture-channel", ExpiresAt: time.Now().Add(time.Hour),
	}))
	require.NoError(t, intents.Create(&ManualRoutingIntent{
		IntentUID: "intent-expired", IntentType: IntentTypeChannelTrial, ChannelKind: "chat",
		ChannelUID: "fixture-channel", ExpiresAt: time.Now().Add(-time.Hour),
	}))

	for i := 0; i < 22; i++ {
		health := HealthStateDead
		if i%2 == 1 {
			health = HealthStateMisconfigured
		}
		require.NoError(t, mgr.ProfileStore().Upsert(&KeyEndpointProfile{
			EndpointUID: fmt.Sprintf("actionable-%d", i), ChannelUID: "fixture-channel", ChannelKind: "chat",
			BaseURL: "https://fixture.example.test", HealthState: health, SuggestedAction: ActionFix,
		}))
	}
	require.NoError(t, mgr.ProfileStore().Upsert(&KeyEndpointProfile{
		EndpointUID: "no-action", ChannelUID: "fixture-channel", HealthState: HealthStateDead, SuggestedAction: ActionNone,
	}))
	require.NoError(t, mgr.ProfileStore().Upsert(&KeyEndpointProfile{
		EndpointUID: "healthy", ChannelUID: "healthy-channel", HealthState: HealthStateHealthy, SuggestedAction: ActionNone,
	}))

	response := readCockpitOverview(t, mgr)
	require.Equal(t, 2, response.Health.TotalChannels)
	require.Equal(t, 24, response.Health.TotalEndpoints)
	require.Equal(t, 12, response.Health.StateCounts[string(HealthStateDead)])
	require.Equal(t, 11, response.Health.StateCounts[string(HealthStateMisconfigured)])
	require.Equal(t, 1, response.Health.StateCounts[string(HealthStateHealthy)])
	require.Equal(t, CockpitSubscriptionSummary{
		Total: 3, BalanceByCode: map[string]float64{"USD": 13, "unknown": 3},
		CountByMode: map[string]int{"official_api": 2, "unknown": 1},
		CountByTier: map[string]int{"official": 2, "unknown": 1},
	}, response.Subscriptions)
	require.Equal(t, CockpitLocalRuntimeSummary{
		Total: 2, StatusCounts: map[string]int{"healthy": 1, "unknown": 1}, TotalModels: 2,
	}, response.LocalRuntimes)
	require.Equal(t, CockpitManualIntentSummary{ActiveCount: 1, TotalCount: 2}, response.ManualIntents)
	require.Len(t, response.TodoItems, 20)
	for _, item := range response.TodoItems {
		require.Contains(t, item.EndpointUID, "actionable-")
		require.Equal(t, "fixture-channel", item.ChannelUID)
		require.Equal(t, string(ActionFix), item.SuggestedAction)
	}
}

func TestCockpitOverviewHasAnEmptyTodoListWithoutOptionalStores(t *testing.T) {
	response := readCockpitOverview(t, newTestManagerForCoverage(t))
	require.Zero(t, response.Health.TotalChannels)
	require.Zero(t, response.Subscriptions.Total)
	require.Zero(t, response.LocalRuntimes.Total)
	require.Zero(t, response.ManualIntents.TotalCount)
	require.NotNil(t, response.TodoItems)
	require.Empty(t, response.TodoItems)
}

func readCockpitOverview(t *testing.T, manager *Manager) CockpitOverviewResponse {
	t.Helper()
	app := httpbridge.NewApp()
	RegisterCockpitRoutes(app.Group("/api"), manager)
	recorder := httptest.NewRecorder()
	httpbridge.Handler(app).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/cockpit/overview", nil))
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var response CockpitOverviewResponse
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	return response
}
