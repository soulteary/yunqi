package autopilot

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/eventbus"
	"github.com/stretchr/testify/require"
)

func TestManagerPersistsEventsFromWiredBus(t *testing.T) {
	profiles, err := NewProfileStore(filepath.Join(t.TempDir(), "manager-events.sqlite"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, profiles.Close()) })
	db := profiles.DB()
	store, err := NewStateEventStoreWithDB(db)
	require.NoError(t, err)
	bus := eventbus.NewBus()
	manager := &Manager{}
	manager.WireEventBus(bus, nil)
	require.Same(t, bus, manager.EventBus())
	require.Zero(t, bus.SubscriberCount())

	manager.WireEventBus(bus, store)
	t.Cleanup(manager.stateEventUnsub)
	require.Same(t, store, manager.StateEventStore())
	require.Equal(t, 1, bus.SubscriberCount())

	event := eventbus.Event{
		UID: "manager-bus-fixture", Type: eventbus.TypeCircuitBreakerStateChanged,
		Scope: eventbus.ScopeMetrics, Subject: "chat-fixture", ChannelKind: "chat",
		From: "open", To: "closed", Cause: "probe_succeeded",
		CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	bus.Publish(event)
	require.Eventually(t, func() bool {
		var count int
		err := db.QueryRow("SELECT COUNT(*) FROM state_events WHERE uid = ?", event.UID).Scan(&count)
		return err == nil && count == 1
	}, 3*time.Second, 10*time.Millisecond)
	reopened, err := NewStateEventStoreWithDB(db)
	require.NoError(t, err)
	require.Equal(t, []*eventbus.Event{&event}, reopened.ListBySubject(event.Subject, 10))

	manager.stateEventUnsub()
	require.Zero(t, bus.SubscriberCount())
}

func TestManagerNormalizesOpenAIRateLimitHeadersAndMetersRequests(t *testing.T) {
	bucketStore := NewTimeBucketStore()
	manager := &Manager{
		rateLimitDiscoverer: NewRateLimitDiscoverer(RateLimitDiscovererConfig{QuietLogs: true}),
		timeBucketStore:     bucketStore,
		usageMeter:          NewUsageMeter(UsageMeterConfig{Windows: []string{"day"}, QuietLogs: true}, nil),
	}
	const endpoint = "fixture-openai-endpoint"
	headers := http.Header{}
	headers.Set("X-Ratelimit-Limit-Requests", "150")
	headers.Set("X-Ratelimit-Remaining-Requests", "12")
	headers.Set("X-Ratelimit-Reset-Requests", "2m30s")
	require.True(t, manager.ObserveRateLimitSignal(endpoint, 1, "fixture-metrics", "chat", "fixture-chat", true, 200, headers, http.StatusOK, ""))

	state := manager.rateLimitDiscoverer.GetState(endpoint)
	require.NotNil(t, state)
	require.Equal(t, RateLimitSourceHeader, state.Source)
	require.Equal(t, 60, state.EstimatedRPM)
	require.Equal(t, 150, state.WindowSeconds)

	headers.Set("X-Ratelimit-Limit-Requests", "-1")
	headers.Set("X-Ratelimit-Remaining-Requests", "unknown")
	headers.Set("X-Ratelimit-Reset-Requests", "yesterday")
	manager.ObserveRateLimitSignal(endpoint, 1, "fixture-metrics", "chat", "fixture-chat", false, 110, headers, http.StatusOK, "")
	manager.ObserveRateLimitSignal(endpoint, 1, "fixture-metrics", "chat", "fixture-chat", false, 20, nil, http.StatusBadGateway, "")
	state = manager.rateLimitDiscoverer.GetState(endpoint)
	require.Equal(t, 60, state.EstimatedRPM)
	require.Equal(t, 2, state.ObserveCount)

	windows := manager.usageMeter.ComputeWindows(endpoint)
	require.Len(t, windows, 1)
	require.Equal(t, "requests", windows[0].Unit)
	require.Equal(t, float64(3), windows[0].Used)

	var requests, successes int64
	for _, bucket := range bucketStore.GetBuckets(endpoint, 6) {
		requests += int64(bucket.RequestCount)
		successes += int64(bucket.SuccessCount)
	}
	require.EqualValues(t, 3, requests)
	require.EqualValues(t, 2, successes)
}

func TestManagerAttributesUsageByKeyAndTaskDomain(t *testing.T) {
	accumulator := NewUsagePatternAccumulator(7)
	manager := &Manager{usagePatternAccumulator: accumulator}
	manager.RecordUsagePattern("fixture-key-a", "responses", "channel-a", "fixture-model", "")
	manager.RecordUsagePattern("fixture-key-a", "chat", "channel-a", "other-model", TaskDomainGeneral)
	manager.RecordUsagePattern("fixture-key-a", "chat", "channel-b", "fixture-model", TaskDomainCoding)
	manager.RecordUsagePattern("fixture-key-b", "responses", "channel-c", "fixture-model", TaskDomainGeneral)
	manager.RecordUsagePattern("fixture-key-a", "chat", "", "fixture-model", TaskDomainGeneral)
	manager.RecordUsagePattern("", "responses", "channel-a", "fixture-model", "")

	require.Equal(t, []ChannelUsageStat{{ChannelUID: "channel-a", Count: 2}},
		accumulator.ChannelDistribution("fixture-key-a", TaskDomainGeneral, 1))
	require.Equal(t, []ChannelUsageStat{{ChannelUID: "channel-b", Count: 1}},
		accumulator.ChannelDistribution("fixture-key-a", TaskDomainCoding, 1))
	require.Equal(t, []ChannelUsageStat{{ChannelUID: "channel-c", Count: 1}},
		accumulator.ChannelDistribution("fixture-key-b", TaskDomainGeneral, 1))
	require.Empty(t, accumulator.ChannelDistribution("", TaskDomainGeneral, 1))
}
