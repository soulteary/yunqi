package handlers

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/eventbus"
	"github.com/stretchr/testify/require"
)

func TestCapabilityDriftPublishesDeclaredAndObservedEvidence(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(configPath, []byte("{}"), 0600))
	manager, err := config.NewConfigManager(configPath, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })

	previous := capabilityTestEventBus
	bus := eventbus.NewBus()
	SetCapabilityTestEventBus(bus)
	t.Cleanup(func() { SetCapabilityTestEventBus(previous) })
	events, unsubscribe := bus.Subscribe(eventbus.TypeCapabilityDrift)
	t.Cleanup(unsubscribe)

	channel := &config.UpstreamConfig{
		ChannelUID: "fixture-channel", Name: "Fixture Chat", ServiceType: "openai",
		ModelCapabilities: map[string]config.UpstreamModelCapability{
			"fixture-reasoner": {
				ContextWindowTokens: 64000, MaxOutputTokens: 3200,
				ThinkingMode: "supported", ReasoningEfforts: []string{"low", "high"},
			},
		},
	}
	const model = "fixture-reasoner"
	message := "provider returned model unavailable"
	result := ModelTestResult{ActualModel: "fixture-upstream", Error: &message, Latency: 73, statusCode: http.StatusNotFound}
	logModelCapabilityDrift(result, channel, "chat", model, manager)

	select {
	case event := <-events:
		require.NotEmpty(t, event.UID)
		require.Equal(t, eventbus.ScopeConfig, event.Scope)
		require.Equal(t, "fixture-channel", event.Subject)
		require.Equal(t, "chat", event.ChannelKind)
		require.Equal(t, []string{"probe_success"}, event.Payload["driftFields"])
		require.Equal(t, model, event.Payload["model"])
		require.Equal(t, "fixture-upstream", event.Payload["actualModel"])
		declared, ok := event.Payload["declared"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, model, declared["matchedPattern"])
		require.EqualValues(t, 64000, declared["contextWindow"])
		require.EqualValues(t, 3200, declared["maxOutput"])
		require.Equal(t, "supported", declared["thinkingMode"])
		require.Equal(t, []string{"low", "high"}, declared["reasoningEfforts"])
		actual, ok := event.Payload["actual"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, false, actual["success"])
		require.Equal(t, message, actual["error"])
		require.EqualValues(t, 73, actual["latencyMs"])
	default:
		t.Fatal("known capability failure did not publish an observation")
	}

	logModelCapabilityDrift(ModelTestResult{Success: true}, channel, "chat", model, manager)
	logModelCapabilityDrift(ModelTestResult{statusCode: http.StatusPaymentRequired}, channel, "chat", model, manager)
	logModelCapabilityDrift(result, channel, "chat", "undeclared-fixture", manager)
	select {
	case event := <-events:
		t.Fatalf("unexpected capability drift for success, account quota, or undeclared model: %+v", event)
	default:
	}
}

func TestCapabilityProbeModelFilterPreservesVerifiedCatalogOrder(t *testing.T) {
	probeModels := []string{"verified-large", "verified-base", "verified-small"}
	require.Equal(t, probeModels, filterCapabilityProbeModels(probeModels, nil))
	require.Equal(t, []string{"verified-large", "verified-small"},
		filterCapabilityProbeModels(probeModels, []string{"verified-small", "unknown", "verified-large", "verified-small"}))
	require.Empty(t, filterCapabilityProbeModels(probeModels, []string{"unknown"}))
}
