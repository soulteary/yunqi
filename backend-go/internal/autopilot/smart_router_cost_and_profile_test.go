package autopilot

import (
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestSmartRouterUsesCredentialSubscriptionCostAndCatalogFallback(t *testing.T) {
	now := time.Date(2026, time.December, 2, 12, 0, 0, 0, time.UTC)
	routing := config.DefaultAutopilotRoutingConfig()
	routing.CostOptimization.ExchangeRateQuotes = []config.ExchangeRateQuote{
		{SourceAmount: 1, SourceUnit: "USD", TargetAmount: 7, TargetUnit: "CNY", UpdatedAt: now},
	}
	routing.CostOptimization.ExchangeRateSnapshot = &config.ExchangeRateSnapshot{Version: 42, BuiltAt: now}
	manager, cleanup := createTestConfigManager(t, config.Config{AutopilotRouting: routing})
	t.Cleanup(cleanup)
	store := newTestSubscriptionStore(t)
	router := NewSmartRouter(nil, nil, nil, manager)
	router.SetSubscriptionStore(store)
	router.now = func() time.Time { return now }

	paid, credited := 7.0, 2.0
	require.NoError(t, store.Create(&SubscriptionProfile{
		SubscriptionUID: "fixture-priced", PaymentAmount: &paid, PaymentUnit: "CNY",
		CreditAmount: &credited, CreditUnit: "USD",
	}))
	require.NoError(t, store.Create(&SubscriptionProfile{
		SubscriptionUID: "fixture-unquoted", PaymentAmount: &paid, PaymentUnit: "UNQUOTED",
		CreditAmount: &credited, CreditUnit: "USD",
	}))
	const model = "fixture-priced-model"
	input, output := 2.0, 4.0
	pricing := &config.ModelPricing{InputCacheMissPrice: &input, OutputPrice: &output}
	const kind = "messages"
	maxMultiplier := 3.0
	upstream := &config.UpstreamConfig{
		ChannelUID: "fixture-cost-route", BaseURLs: []string{"https://unknown.invalid", "https://api.deepseek.com"},
		MaxGroupMultiplier: &maxMultiplier,
		ModelCapabilities:  map[string]config.UpstreamModelCapability{model: {Pricing: pricing}},
	}
	list := metrics.CalculateTokenCostUSDWithPricing(pricing, 1_000_000, 1_000_000, 1_000_000, 1_000_000)
	require.Greater(t, list, 0.0)
	for _, test := range []struct {
		name       string
		uid        string
		multiplier float64
		costFactor float64
	}{
		{"conversion", "fixture-priced", 2, 1},
		{"missing conversion", "fixture-unquoted", 2, 2},
		{"missing subscription", "fixture-missing", 2, 2},
		{"no subscription", "", 2, 2},
		{"over-limit multiplier", "fixture-priced", 4, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			credential := &routingKeyCandidate{Config: config.APIKeyConfig{
				Key: "fixture-key", KeyUID: "fixture-pricing-key", SourceSubscriptionUID: test.uid,
				GroupMultiplier: &test.multiplier,
			}}
			entry := router.buildChannelEntryForKey(scheduler.ChannelInfo{}, upstream, kind, model, nil, credential, nil, "", TaskClassWorker)
			require.InDelta(t, list*test.costFactor, entry.EstimatedCost, 0.000001)
		})
	}
}

func TestSmartRouterBuildsCandidateFromSiblingProfileWhenPhysicalProfileIsMissing(t *testing.T) {
	const endpoint = "https://shared.invalid/v1"
	const route, sibling = "fixture-messages", "fixture-chat"
	routing := config.DefaultAutopilotRoutingConfig()
	routing.LogicalChannelScoringEnabled = boolPtr(true)
	manager, cleanup := createTestConfigManager(t, config.Config{
		AutopilotRouting: routing,
		Upstream:         []config.UpstreamConfig{{ChannelUID: route, Name: "target", BaseURL: endpoint, ServiceType: "claude", APIKeys: []string{"fixture-key"}}},
		ChatUpstream:     []config.UpstreamConfig{{ChannelUID: sibling, Name: "sibling", BaseURL: endpoint, ServiceType: "openai", APIKeys: []string{"fixture-key"}}},
	})
	t.Cleanup(cleanup)
	store := newTestProfileStore(t)
	require.NoError(t, store.Upsert(&KeyEndpointProfile{
		EndpointUID: "fixture-endpoint", ChannelUID: sibling, ChannelKind: "chat", BaseURL: endpoint,
		HealthState: HealthStateHealthy, OriginTier: string(OriginTierFirst), SupportsVision: true,
		SupportsReasoning: true, SupportsToolCalls: true, Confidence: 0.9,
		QualityTier: QualityTierPremium, StabilityTier: StabilityTierStable, SpeedTier: SpeedTierFast, CostTier: CostTierCheap,
	}))
	router := NewSmartRouter(store, nil, nil, manager)
	upstream := manager.GetConfig().Upstream[0]
	for _, disableVision := range []bool{false, true} {
		upstream.NoVision = disableVision
		entry := router.buildChannelEntry(scheduler.ChannelInfo{}, &upstream, "", "fixture-model", nil)
		require.Equal(t, route, entry.ChannelUID)
		require.Equal(t, "messages", entry.ChannelKind)
		require.Equal(t, HealthStateHealthy, entry.HealthState)
		require.Equal(t, CostTierCheap, entry.ScoringCandidate.CostTier)
		require.True(t, entry.SupportsToolCalls)
		require.True(t, entry.SupportsReasoning)
		require.Equal(t, !disableVision, entry.SupportsVision)
	}
	upstream.ChannelUID = "fixture-isolated"
	entry := router.buildChannelEntry(scheduler.ChannelInfo{}, &upstream, "messages", "fixture-model", nil)
	require.Equal(t, HealthStateUnknown, entry.HealthState)
	require.False(t, entry.SupportsToolCalls)
}
