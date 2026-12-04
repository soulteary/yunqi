package autopilot

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
)

func TestManagerCollectAllRefreshesLearnedProfileEvidence(t *testing.T) {
	const channelUID = "channel-learned-profile"
	const baseURL = "https://learned.example.com"
	const apiKey = "fixture-key"
	cfgManager, cleanup := createTestConfigManager(t, config.Config{
		Upstream: []config.UpstreamConfig{{
			ChannelUID: channelUID, BaseURL: baseURL, APIKeys: []string{apiKey}, ServiceType: "claude",
		}},
	})
	t.Cleanup(cleanup)
	db := newTestDB(t)
	store, err := NewProfileStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	provider := newMockProvider(TimeWindowStats{}, KeyCircuitSnapshot{})
	metrics := NewMetricsAdapterManager(map[string]MetricsProvider{"messages": provider})
	manager, err := NewManager(store, metrics, cfgManager, ManagerConfig{QuietLogs: true})
	if err != nil {
		t.Fatal(err)
	}
	manager.usageMeter = NewUsageMeter(UsageMeterConfig{Windows: []string{"day"}, QuietLogs: true}, nil)
	endpointUID := GenerateEndpointUID(channelUID, baseURL, KeyHashFromAPIKey(apiKey))
	seed := newTestProfile(endpointUID, channelUID, "messages", baseURL)
	seed.AvailableModels = []string{"initial-model"}
	if err := store.Upsert(seed); err != nil {
		t.Fatal(err)
	}
	manager.collectAll()

	probeTime := time.Date(2026, time.January, 18, 12, 0, 0, 0, time.UTC)
	profile := store.Get(endpointUID)
	if profile == nil {
		t.Fatal("initial collection did not persist the endpoint")
	}
	profile.AvailableModels = []string{"updated-model"}
	profile.LastProbeAt = &probeTime
	profile.ProbeSuccess = true
	profile.ConsecutiveProbeSuccess = 3
	if err := store.Upsert(profile); err != nil {
		t.Fatal(err)
	}
	limits := seedLearnedProfileRateLimit(t, manager.RateLimitDiscoverer(), endpointUID)
	manager.UsageMeter().RecordRequest(endpointUID, 0, RequestRecordMeta{})
	manager.UsageMeter().RecordRequest(endpointUID, 0, RequestRecordMeta{})
	manager.collectAll()

	reloaded, err := NewProfileStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	collected := reloaded.Get(endpointUID)
	checkCollectedLearnedProfile(t, collected, probeTime, limits)
	checkCollectedGroupChange(t, collected)
	events := manager.ChangelogStore().ListByChannel(channelUID, 10)
	if !slices.ContainsFunc(events, func(event *ProfileChangeEvent) bool {
		return event.EndpointUID == endpointUID && event.EventType == EventTypeProfileUpdated &&
			strings.Contains(event.Summary, "modelList: changed")
	}) {
		t.Errorf("channel changelog is missing the learned model-list update: %+v", events)
	}
}

func seedLearnedProfileRateLimit(t *testing.T, discoverer *RateLimitDiscoverer, endpointUID string) SuggestedLimitResult {
	t.Helper()
	discoverer.Observe(endpointUID, RateLimitSignal{Source: SignalSourceHeader, Limit: 120, WindowSeconds: 120})
	for range latencyWarmupSamples {
		discoverer.Observe(endpointUID, RateLimitSignal{Source: SignalSourceSuccess, IsStreaming: true, LatencyMs: 20})
	}
	for range latencySlowStreakThreshold {
		discoverer.Observe(endpointUID, RateLimitSignal{Source: SignalSourceSuccess, IsStreaming: true, LatencyMs: 60_000})
	}
	limits := discoverer.SuggestedLimit(endpointUID)
	if limits.RPM != 60 || limits.MaxConcurrent <= 0 || limits.Source != RateLimitSourceHeader {
		t.Fatalf("fixture did not learn the desired rate limits: %+v", limits)
	}
	return limits
}

func checkCollectedLearnedProfile(t *testing.T, profile *KeyEndpointProfile, probeTime time.Time, limits SuggestedLimitResult) {
	t.Helper()
	if profile == nil {
		t.Fatal("refreshed endpoint was not persisted")
	}
	if profile.LastProbeAt == nil || !profile.LastProbeAt.Equal(probeTime) ||
		!profile.ProbeSuccess || profile.ConsecutiveProbeSuccess != 3 {
		t.Errorf("previous probe result was not preserved: %+v", profile)
	}
	if profile.DiscoveredRPM != limits.RPM || profile.DiscoveredMaxConcurrent != limits.MaxConcurrent ||
		profile.RateLimitSource != string(limits.Source) {
		t.Errorf("learned limit fields = %+v, want rate and concurrency from %+v", profile, limits)
	}
	if len(profile.UsageWindows) != 1 || profile.UsageWindows[0].Window != "day" ||
		profile.UsageWindows[0].Used != 2 || profile.UsageWindows[0].Unit != "requests" {
		t.Errorf("collected usage windows = %+v, want two daily requests", profile.UsageWindows)
	}
}

func checkCollectedGroupChange(t *testing.T, profile *KeyEndpointProfile) {
	t.Helper()
	group := profile.LastGroupChange
	if group == nil || profile.GroupChangedAt == nil || group.NewHash != profile.ModelListHash ||
		!slices.Equal(group.AddedModels, []string{"updated-model"}) ||
		!slices.Equal(group.RemovedModels, []string{"initial-model"}) {
		t.Errorf("persisted model group change = %+v, want updated-model to replace initial-model", group)
	}
}
