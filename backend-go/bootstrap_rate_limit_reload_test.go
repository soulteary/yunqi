package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/ratelimit"
	"github.com/stretchr/testify/require"
)

func TestApplicationRateLimitBootstrapReloadsChannelAssignments(t *testing.T) {
	auto := true
	channel := func(uid, service string, rpm, concurrent int) config.UpstreamConfig {
		return config.UpstreamConfig{
			ChannelUID: uid, ServiceType: service, BaseURL: "http://127.0.0.1:1/" + uid, APIKeys: []string{"fixture-key"},
			RateLimitRPM: rpm, RateLimitWindowMinutes: 30, RateLimitMaxConcurrent: concurrent, RateLimitAutoFromHeaders: &auto,
		}
	}
	state := config.Config{
		Upstream:          []config.UpstreamConfig{channel("messages", "claude", 31, 1)},
		ChatUpstream:      []config.UpstreamConfig{channel("chat", "openai", 32, 2)},
		ResponsesUpstream: []config.UpstreamConfig{channel("responses", "responses", 33, 3)},
		GeminiUpstream:    []config.UpstreamConfig{channel("gemini", "gemini", 34, 4)},
		ImagesUpstream:    []config.UpstreamConfig{channel("images", "openai", 35, 5)},
		VectorsUpstream:   []config.UpstreamConfig{channel("vectors", "openai", 36, 6)},
	}
	filename := filepath.Join(t.TempDir(), "config.json")
	encode := func(value config.Config) []byte {
		t.Helper()
		data, err := json.Marshal(value)
		require.NoError(t, err)
		return data
	}
	require.NoError(t, os.WriteFile(filename, encode(state), 0600))
	manager, err := config.NewConfigManager(filename, "")
	require.NoError(t, err)
	defer func() { _ = manager.Close() }()
	app := application{cfgManager: manager}
	app.initRateLimits()
	defer app.rateLimitManager.Stop()

	status := app.rateLimitManager.GetStatus(time.Now())
	for i, protocol := range []string{"Messages", "Chat", "Responses", "Gemini", "Images", "Vectors"} {
		got, ok := status[protocol+":0"]
		require.True(t, ok, protocol)
		require.Equal(t, 31+i, got.MaxRequests, protocol)
		require.Equal(t, i+1, got.MaxConcurrent, protocol)
	}

	current := app.rateLimitManager.Get("Vectors", 0)
	current.SetCooldown(time.Now().Add(time.Hour))
	app.rateLimitManager.GetOrCreateScoped("Vectors", 0, "embedding", ratelimit.Config{RPM: 73})

	state = manager.GetConfig()
	state.VectorsUpstream[0] = channel("replacement-vectors", "openai", 51, 7)
	state.ChatUpstream = nil
	replacement := filename + ".next"
	require.NoError(t, os.WriteFile(replacement, encode(state), 0600))
	require.NoError(t, os.Rename(replacement, filename))
	require.Eventually(t, func() bool {
		limiter := app.rateLimitManager.Get("Vectors", 0)
		return limiter != nil && limiter.GetRPM() == 51 && app.rateLimitManager.Get("Chat", 0) == nil
	}, 5*time.Second, 10*time.Millisecond, "channel limiter map did not follow the saved configuration")

	reloaded := app.rateLimitManager.Get("Vectors", 0)
	require.NotSame(t, current, reloaded)
	require.Equal(t, 7, reloaded.GetMaxConcurrent())
	onCooldown, _ := reloaded.InCooldown(time.Now())
	require.False(t, onCooldown)
	require.Nil(t, app.rateLimitManager.GetScoped("Vectors", 0, "embedding"))
}
