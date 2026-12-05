package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/soulteary/yunqi/internal/eventbus"
	"github.com/stretchr/testify/require"
)

func TestConfigRuntimeReloadPublishesCurrentAndPreviousChannelCounts(t *testing.T) {
	manager := newLogicalTestCM(t, func(cfg *Config) {
		cfg.Upstream = []UpstreamConfig{{
			ChannelUID: "fixture-messages-route", ServiceType: "claude", BaseURL: "https://messages.example.test",
		}}
	})
	manager.CloseWatcher()
	bus := eventbus.NewBus()
	manager.SetEventBus(bus)
	notices, unsubscribe := bus.Subscribe(eventbus.TypeConfigReloaded)
	t.Cleanup(unsubscribe)
	desired := Config{
		Upstream: []UpstreamConfig{{
			ChannelUID: "fixture-messages-route", ServiceType: "claude", BaseURL: "https://messages.example.test",
		}},
		ResponsesUpstream: []UpstreamConfig{{
			ChannelUID: "fixture-responses-route", ServiceType: "responses", BaseURL: "https://responses.example.test",
		}},
	}
	document, err := json.Marshal(desired)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manager.configFile, document, 0600))
	require.NoError(t, manager.loadConfig())

	select {
	case event := <-notices:
		require.Equal(t, eventbus.ScopeConfig, event.Scope)
		require.Equal(t, "config", event.Subject)
		require.EqualValues(t, 1, event.Payload["priorChannelCount"])
		require.EqualValues(t, 2, event.Payload["channelCount"])
		require.EqualValues(t, 2, event.Payload["logicalChannelCount"])
	default:
		t.Fatal("configuration reload emitted no state event")
	}
}

func TestConfigRuntimeOverrideTTLNormalizesUnsupportedValuesAndReleasesLockAfterWriteFailure(t *testing.T) {
	manager := newLogicalTestCM(t, nil)
	manager.CloseWatcher()

	configFile := manager.configFile
	manager.configFile = filepath.Join(t.TempDir(), "missing", "config.json")
	require.Error(t, manager.SetOverrideTTLMinutes(120))
	manager.configFile = configFile
	require.NoError(t, manager.SetOverrideTTLMinutes(-1))
	require.Equal(t, -1, manager.GetConfig().OverrideTTLMinutes)
	require.NoError(t, manager.SetOverrideTTLMinutes(45))
	require.Equal(t, 30, manager.GetConfig().OverrideTTLMinutes)

	reloaded, err := NewConfigManager(configFile, filepath.Join(t.TempDir(), "backups"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reloaded.Close()) })
	require.Equal(t, 30, reloaded.GetConfig().OverrideTTLMinutes)
}
