package autopilot

import (
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/metrics"
	"github.com/stretchr/testify/require"
)

func TestManagerWorkerPersistsMetricsFromMatchingProtocol(t *testing.T) {
	const baseURL, apiKey, serviceType = "https://worker.invalid", "fixture-worker-key", "openai"
	messages := metrics.NewMetricsManager()
	chat := metrics.NewMetricsManager()
	t.Cleanup(messages.Stop)
	t.Cleanup(chat.Stop)
	messages.RecordSuccess(baseURL, apiKey, serviceType, "fixture-model")
	messages.RecordFailure(baseURL, apiKey, serviceType, "fixture-model")
	chat.RecordFailure(baseURL, apiKey, serviceType, "fixture-model")

	require.Nil(t, NewMetricsManagerAdapter(nil))
	adapter := NewMetricsAdapterManager(map[string]MetricsProvider{
		"messages": NewMetricsManagerAdapter(messages),
		"chat":     NewMetricsManagerAdapter(chat),
	})
	window := adapter.GetTimeWindowStatsForKey("messages", baseURL, apiKey, serviceType, time.Hour)
	require.EqualValues(t, 2, window.RequestCount)
	require.EqualValues(t, 1, window.SuccessCount)
	require.EqualValues(t, 1, window.FailureCount)
	decayed := adapter.GetDecayedStatsForKey("messages", baseURL, apiKey, serviceType, time.Hour)
	require.Positive(t, decayed.SuccessCount)
	require.Positive(t, decayed.FailureCount)
	require.NotNil(t, adapter.GetKeySnapshot("messages", baseURL, apiKey, serviceType).LastSuccessAt)
	require.Nil(t, adapter.GetKeySnapshot("chat", baseURL, apiKey, serviceType).LastSuccessAt)
	require.Nil(t, adapter.GetKeySnapshot("messages", baseURL, "fixture-missing-key", serviceType).LastSuccessAt)

	upstream := config.UpstreamConfig{ServiceType: serviceType, BaseURL: baseURL, APIKeys: []string{apiKey}, Status: "active"}
	messageUpstream, chatUpstream := upstream, upstream
	messageUpstream.ChannelUID, messageUpstream.Name = "worker-messages", "Messages"
	chatUpstream.ChannelUID, chatUpstream.Name = "worker-chat", "Chat"
	cfg, cleanup := createTestConfigManager(t, config.Config{
		Upstream:     []config.UpstreamConfig{messageUpstream},
		ChatUpstream: []config.UpstreamConfig{chatUpstream},
	})
	t.Cleanup(cleanup)
	db := newTestDB(t)
	store, err := NewProfileStoreWithDB(db)
	require.NoError(t, err)
	manager, err := NewManager(store, adapter, cfg, ManagerConfig{WorkerInterval: time.Hour, QuietLogs: true})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	manager.StartWorker(t.Context())

	keyHash := KeyHashFromAPIKey(apiKey)
	messageID := GenerateEndpointUID(messageUpstream.ChannelUID, baseURL, keyHash)
	chatID := GenerateEndpointUID(chatUpstream.ChannelUID, baseURL, keyHash)
	require.Eventually(t, func() bool {
		return store.Get(messageID) != nil && store.Get(chatID) != nil
	}, 10*time.Second, 10*time.Millisecond, "initial collection did not create both protocol profiles")
	manager.Stop()

	reloaded, err := NewProfileStoreWithDB(db)
	require.NoError(t, err)
	messageProfile, chatProfile := reloaded.Get(messageID), reloaded.Get(chatID)
	require.NotNil(t, messageProfile)
	require.NotNil(t, chatProfile)
	require.Equal(t, "messages", messageProfile.ChannelKind)
	require.Equal(t, "chat", chatProfile.ChannelKind)
	require.Equal(t, 0.5, messageProfile.SuccessRate15m)
	require.Zero(t, chatProfile.SuccessRate15m)
}
