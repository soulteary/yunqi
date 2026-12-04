package config

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestChannelRegistryPreservesIdentityAndRestoresKeysAcrossKinds(t *testing.T) {
	for _, kind := range []ChannelKind{ChannelKindMessages, ChannelKindChat, ChannelKindResponses,
		ChannelKindGemini, ChannelKindImages, ChannelKindVectors} {
		t.Run(string(kind), func(t *testing.T) {
			cm := newTestConfigManager(t, `{"upstream":[]}`)
			spec, err := ChannelKindByName(string(kind))
			require.NoError(t, err)
			loc := ChannelLocation{Kind: kind, Index: 0}
			api := kind.Label()
			uid := "ch_" + string(kind)
			require.Error(t, AddChannelKeyByKind(cm, loc, "spare"))
			require.Error(t, RemoveChannelKeyByKind(cm, loc, "spare"))
			require.NoError(t, AddUpstreamByKind(cm, spec, UpstreamConfig{
				ChannelUID: uid, BaseURL: "https://provider.example.test", APIKeys: []string{"initial"},
			}, "back"))
			require.Equal(t, uid, cm.ChannelUIDByIndex(api, 0))
			require.Empty(t, cm.ChannelUIDByIndex(api, 1))
			require.Empty(t, cm.ChannelUIDByIndex("unknown", 0))
			require.Nil(t, cm.GetUpstreamByUID("unknown", uid))
			require.Nil(t, cm.GetUpstreamByUID(api, "not-found"))
			require.Nil(t, cm.GetUpstreamByUID("", " "))

			snapshot := cm.GetUpstreamByUID(api, " "+uid+" ")
			require.NotNil(t, snapshot)
			require.Equal(t, spec.DefaultServiceType, snapshot.ServiceType)
			snapshot.APIKeys[0] = "caller-mutation"
			require.Equal(t, []string{"initial"}, cm.GetUpstreamByUID("", uid).APIKeys)

			require.NoError(t, AddChannelKeyByKind(cm, loc, "spare"))
			require.Error(t, AddChannelKeyByKind(cm, loc, "spare"))
			require.NoError(t, RemoveChannelKeyByKind(cm, loc, "spare"))
			require.Error(t, RemoveChannelKeyByKind(cm, loc, "spare"))
			require.Equal(t, []string{"spare"}, cm.GetUpstreamByUID(api, uid).HistoricalAPIKeys)
			require.NoError(t, AddChannelKeyByKind(cm, loc, "spare"))
			require.Equal(t, []string{"initial", "spare"}, cm.GetUpstreamByUID(api, uid).APIKeys)
			require.Empty(t, cm.GetUpstreamByUID(api, uid).HistoricalAPIKeys)

			removed, err := RemoveUpstreamByKind(cm, loc)
			require.NoError(t, err)
			require.Equal(t, uid, removed.ChannelUID)
			require.Nil(t, cm.GetUpstreamByUID("", uid))
			_, err = RemoveUpstreamByKind(cm, loc)
			require.Error(t, err)
		})
	}
}

func TestCircuitBreakerConfigClampsUpdatesAndPreservesExistingFields(t *testing.T) {
	cm := newTestConfigManager(t, `{"upstream":[]}`)
	cm.CloseWatcher()
	require.Zero(t, cm.GetCircuitBreakerConfig())
	observed := make(chan CircuitBreakerConfig, 2)
	cm.RegisterOnConfigChange(func(cfg Config) { observed <- *cfg.CircuitBreaker })
	awaitConfig := func() CircuitBreakerConfig {
		t.Helper()
		select {
		case update := <-observed:
			return update
		case <-time.After(5 * time.Second):
			t.Fatal("missing circuit breaker configuration callback")
			return CircuitBreakerConfig{}
		}
	}
	tooSmall, tooLarge := 0, 1_000_000
	tooLowRate, tooHighRate := 0.0, 2.0
	require.NoError(t, cm.SetCircuitBreakerConfig(CircuitBreakerConfig{
		WindowSize: &tooSmall, FailureThreshold: &tooLowRate, ConsecutiveFailuresThreshold: &tooLarge,
		RequestTimeoutMs: &tooSmall, ResponseHeaderTimeoutMs: &tooLarge,
		StreamFirstContentTimeoutMs: &tooSmall, StreamInactivityTimeoutMs: &tooLarge, StreamToolCallIdleTimeoutMs: &tooSmall,
	}))
	first := awaitConfig()
	require.Equal(t, 3, *first.WindowSize)
	require.Equal(t, 0.01, *first.FailureThreshold)
	require.Equal(t, 100, *first.ConsecutiveFailuresThreshold)
	require.Equal(t, MinRequestTimeoutMs, *first.RequestTimeoutMs)
	require.Equal(t, MaxResponseHeaderTimeoutMs, *first.ResponseHeaderTimeoutMs)
	require.Equal(t, 5000, *first.StreamFirstContentTimeoutMs)
	require.Equal(t, 180000, *first.StreamInactivityTimeoutMs)
	require.Equal(t, 30000, *first.StreamToolCallIdleTimeoutMs)

	require.NoError(t, cm.SetCircuitBreakerConfig(CircuitBreakerConfig{
		WindowSize: &tooLarge, FailureThreshold: &tooHighRate, ConsecutiveFailuresThreshold: &tooSmall,
		StreamFirstContentTimeoutMs: &tooLarge, StreamInactivityTimeoutMs: &tooSmall, StreamToolCallIdleTimeoutMs: &tooLarge,
	}))
	second := awaitConfig()
	require.Equal(t, 100, *second.WindowSize)
	require.Equal(t, 1.0, *second.FailureThreshold)
	require.Equal(t, 1, *second.ConsecutiveFailuresThreshold)
	require.Equal(t, MinRequestTimeoutMs, *second.RequestTimeoutMs)
	require.Equal(t, MaxResponseHeaderTimeoutMs, *second.ResponseHeaderTimeoutMs)
	require.Equal(t, 300000, *second.StreamFirstContentTimeoutMs)
	require.Equal(t, 1000, *second.StreamInactivityTimeoutMs)
	require.Equal(t, 300000, *second.StreamToolCallIdleTimeoutMs)

	reloaded, err := NewConfigManager(cm.configFile, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reloaded.Close()) })
	require.Equal(t, second, reloaded.GetCircuitBreakerConfig())
}
