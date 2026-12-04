package messages

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMessagesStreamingFallbackCommitsOnlyTheCompleteProviderStream(t *testing.T) {
	const empty = `event: message_start
data: {"type":"message_start","message":{"id":"msg_primary","type":"message","role":"assistant","model":"fixture-model","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}

event: message_stop
data: {"type":"message_stop"}

`
	const complete = `event: message_start
data: {"type":"message_start","message":{"id":"msg_backup","type":"message","role":"assistant","model":"fixture-model","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"fixture backup answer"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"input_tokens":3,"output_tokens":5}}

event: message_stop
data: {"type":"message_stop"}

`
	newProvider := func(stream string, hits *atomic.Int32) string {
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			assert.Equal(t, "/v1/messages", r.URL.Path)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, stream)
		}))
		t.Cleanup(provider.Close)
		return provider.URL
	}
	var primaryHits, backupHits atomic.Int32
	manager := setupMessagesTestConfigManager(t, []config.UpstreamConfig{
		{Name: "primary", ChannelUID: "fixture-primary-stream", BaseURL: newProvider(empty, &primaryHits), ServiceType: "claude",
			Status: "active", APIKeys: []string{"fixture-primary"}, Priority: 1, AllowUnknownContext: true},
		{Name: "backup", ChannelUID: "fixture-backup-stream", BaseURL: newProvider(complete, &backupHits), ServiceType: "claude",
			Status: "active", APIKeys: []string{"fixture-backup"}, Priority: 2, AllowUnknownContext: true},
	})
	app := httpbridge.NewApp()
	env := &config.EnvConfig{ProxyAccessKey: "secret-key", MaxRequestBodySize: 1024 * 1024}
	app.Post("/v1/messages", Handler(env, manager, newModelsTestScheduler(manager)))
	got := performMessagesHandlerRequest(t, app, `{"model":"fixture-model","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"fixture request"}]}`)
	require.Equal(t, http.StatusOK, got.Code, got.Body.String())
	assert.True(t, got.Flushed)
	assert.Contains(t, got.Header().Get("Content-Type"), "text/event-stream")
	body := got.Body.String()
	assert.Contains(t, body, "msg_backup")
	assert.Contains(t, body, "fixture backup answer")
	assert.NotContains(t, body, "msg_primary")
	assert.Equal(t, 1, strings.Count(body, "event: message_start"))
	assert.Equal(t, 1, strings.Count(body, "event: message_stop"))
	assert.GreaterOrEqual(t, primaryHits.Load(), int32(1))
	assert.LessOrEqual(t, primaryHits.Load(), int32(2))
	assert.EqualValues(t, 1, backupHits.Load())
}
