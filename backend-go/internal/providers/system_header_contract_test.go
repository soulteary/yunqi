package providers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSystemHeaderFilterKeepsUserAndUnknownBlocks(t *testing.T) {
	prefix := map[string]any{"type": "text", "text": "fixture leading instruction"}
	billing := map[string]any{"type": "text", "text": " x-anthropic-billing-header: fixture "}
	identity := map[string]any{"type": "text", "text": "You are a test agent for Claude Code"}
	user := map[string]any{"type": "text", "text": "Preserve this fixture instruction."}
	unknown := map[string]any{"type": "extension", "value": "fixture"}
	blocks := []any{prefix, billing, identity, user, "legacy fixture", unknown}
	for _, tc := range []struct {
		name    string
		level   SystemHeaderFilterLevel
		want    []any
		changed bool
	}{
		{"none", LevelNoFilter, blocks, false},
		{"identity", LevelCCIdentity, []any{prefix, billing, user, "legacy fixture", unknown}, true},
		{"recognized metadata", LevelAllCCHeaders, []any{prefix, user, "legacy fixture", unknown}, true},
		{"first block", LevelFirstBlock, []any{user, "legacy fixture", unknown}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := FilterSystemHeader(blocks, tc.level)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.changed, changed)
			assert.Equal(t, []any{prefix, billing, identity, user, "legacy fixture", unknown}, blocks)
		})
	}
	got, changed := FilterSystemHeader("fixture system string", LevelFirstBlock)
	assert.Equal(t, "fixture system string", got)
	assert.False(t, changed)
}

func TestSystemHeaderProbeRecordsSuccessAndSkipsFreshCacheEntries(t *testing.T) {
	const channel, keyHash, model = "fixture-channel", "fixture-hash", "fixture-model"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/v1/messages", r.URL.Path)
		assert.Equal(t, "fixture-local-key", r.Header.Get("x-api-key"))
		assert.Equal(t, "2023-06-01", r.Header.Get("anthropic-version"))
		var payload map[string]json.RawMessage
		if assert.NoError(t, json.NewDecoder(r.Body).Decode(&payload)) {
			assert.JSONEq(t, `"fixture-model"`, string(payload["model"]))
			assert.JSONEq(t, `16`, string(payload["max_tokens"]))
			assert.NotEmpty(t, payload["system"])
			assert.NotEmpty(t, payload["messages"])
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	cache := config.NewSystemHeaderFilterCache()
	level, err := ProbeSystemHeaderLevel(t.Context(), channel, keyHash, model, server.URL+"/", "fixture-local-key", cache)
	require.NoError(t, err)
	assert.Equal(t, LevelNoFilter, level)
	entry := cache.Get(channel, keyHash, model)
	require.NotNil(t, entry)
	assert.Equal(t, 1, entry.SuccessCount)
	assert.Zero(t, entry.FailureCount)

	level, err = ProbeSystemHeaderLevel(t.Context(), channel, keyHash, model, "://invalid.example.test", "fixture-local-key", cache)
	require.NoError(t, err)
	assert.Equal(t, LevelNoFilter, level)
	assert.EqualValues(t, 1, requests.Load())
}

func TestSystemHeaderProbeDistinguishesTransportAndUnsupportedShape(t *testing.T) {
	for _, tc := range []struct {
		name, body, wantError string
		status                int
		wantLevel             SystemHeaderFilterLevel
		wantRequests          int32
	}{
		{"unrelated provider error", `{"error":{"message":"fixture upstream unavailable"}}`, "fixture upstream unavailable", http.StatusServiceUnavailable, LevelNoFilter, 1},
		{"unreadable provider error", "fixture non-JSON response", "HTTP 502", http.StatusBadGateway, LevelNoFilter, 1},
		{"no compatible shape", `{"error":{"message":"fixture system instructions unsupported"}}`, "无法兼容任何过滤层级", http.StatusBadRequest, -1, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(server.Close)
			cache := config.NewSystemHeaderFilterCache()
			level, err := ProbeSystemHeaderLevel(t.Context(), "fixture-channel", "fixture-hash", "fixture-model", server.URL, "fixture-local-key", cache)
			require.ErrorContains(t, err, tc.wantError)
			assert.Equal(t, tc.wantLevel, level)
			assert.Equal(t, tc.wantRequests, requests.Load())
			entry := cache.Get("fixture-channel", "fixture-hash", "fixture-model")
			require.NotNil(t, entry)
			assert.Equal(t, 1, entry.FailureCount)
			assert.Zero(t, entry.SuccessCount)
			assert.Contains(t, entry.LastError, tc.wantError)
		})
	}
}

func TestSystemHeaderProbePropagatesRequestConstructionFailures(t *testing.T) {
	cache := config.NewSystemHeaderFilterCache()
	level, err := ProbeSystemHeaderLevel(t.Context(), "fixture-channel", "fixture-hash", "fixture-model", "://invalid.example.test", "fixture-local-key", cache)
	require.ErrorContains(t, err, "missing protocol scheme")
	assert.Equal(t, LevelNoFilter, level)
	entry := cache.Get("fixture-channel", "fixture-hash", "fixture-model")
	require.NotNil(t, entry)
	assert.Equal(t, 1, entry.FailureCount)
}
