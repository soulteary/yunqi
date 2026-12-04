package autopilot

import (
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/ratelimit"
)

func TestManagerClearsLearnedLimitWhenTheLastEndpointIsRemoved(t *testing.T) {
	const channelUID = "channel-learned-limit"
	const baseURL = "https://limit.example.com"
	const apiKey = "fixture-limit-key"
	cfgManager, cleanup := createTestConfigManager(t, config.Config{
		Upstream: []config.UpstreamConfig{{
			ChannelUID: channelUID, BaseURL: baseURL, APIKeys: []string{apiKey}, ServiceType: "claude",
		}},
		AutopilotRouting: activeRoutingCfg(),
	})
	t.Cleanup(cleanup)
	store, err := NewProfileStoreWithDB(newTestDB(t))
	if err != nil {
		t.Fatal(err)
	}
	provider := newMockProvider(TimeWindowStats{}, KeyCircuitSnapshot{})
	metrics := NewMetricsAdapterManager(map[string]MetricsProvider{"messages": provider})
	manager, err := NewManager(store, metrics, cfgManager, ManagerConfig{QuietLogs: true})
	if err != nil {
		t.Fatal(err)
	}

	limiters := ratelimit.NewManager()
	t.Cleanup(limiters.Stop)
	limiter := limiters.GetOrCreate("Messages", 0, ratelimit.Config{})
	discoverer := manager.RateLimitDiscoverer()
	manager.SetRateLimitApplier(NewRateLimitApplier(discoverer, limiters, cfgManager.GetAutopilotRouting, true))

	endpointUID := GenerateEndpointUID(channelUID, baseURL, KeyHashFromAPIKey(apiKey))
	observeHeaderRPM(discoverer, endpointUID, 30)
	manager.collectAll()
	if limiter.GetRPM() != 30 || !limiter.HasDiscoveredRPM() || len(store.ListActive()) != 1 {
		t.Fatalf("collection did not apply the learned limit: RPM=%d, active endpoint count=%d",
			limiter.GetRPM(), len(store.ListActive()))
	}

	if _, err := cfgManager.RemoveUpstream(0); err != nil {
		t.Fatal(err)
	}
	manager.collectAll()
	if limiter.GetRPM() != 0 || limiter.HasDiscoveredRPM() {
		t.Errorf("collection retained the removed endpoint's learned limit: RPM=%d", limiter.GetRPM())
	}
	if len(store.ListActive()) != 0 || store.Get(endpointUID) == nil {
		t.Errorf("collection should retain a historical profile outside the active inventory")
	}
}
