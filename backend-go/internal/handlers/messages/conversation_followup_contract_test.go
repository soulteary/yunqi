package messages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/conversation"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/scheduler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMessagesConversationFollowupsPreserveLastUserTurn(t *testing.T) {
	const sessionID = "fixture-claude-session"
	const task = "Compare the fixture responses."
	const title = "Compare response formats"
	const recap = "The fixtures are ready. Compare the response formats next."
	turns := []struct {
		body, providerText string
	}{
		{body: `{"model":"fixture-model","max_tokens":32,"messages":[{"role":"user","content":"` + task + `"}]}`, providerText: "I checked the fixtures."},
		{body: `{"model":"fixture-model","max_tokens":32,"system":[{"type":"text","text":"Generate a concise title"}],"output_config":{"format":{"type":"json_schema","schema":{"type":"object","required":["title"],"properties":{"title":{"type":"string"}}}}},"messages":[{"role":"user","content":"Generate a title for the comparison."}]}`, providerText: `{"title":"` + title + `"}`},
		{body: `{"model":"fixture-model","max_tokens":32,"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]},"messages":[{"role":"user","content":"The user stepped away and is coming back. Recap in under 40 words, 1-2 plain sentences, no markdown."}]}`, providerText: `{"recap":"` + recap + `"}`},
	}
	for _, multiple := range []bool{false, true} {
		name := "one channel"
		if multiple {
			name = "two channels"
		}
		t.Run(name, func(t *testing.T) {
			var hits atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				id := int(hits.Add(1)) - 1
				if id >= len(turns) {
					t.Error("unexpected extra provider request")
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				assert.Equal(t, "/v1/messages", r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": "msg_fixture", "type": "message", "role": "assistant", "model": "fixture-model", "stop_reason": "end_turn",
					"content": []map[string]string{{"type": "text", "text": turns[id].providerText}},
					"usage":   map[string]int{"input_tokens": 5, "output_tokens": 2},
				})
			}))
			t.Cleanup(upstream.Close)
			channels := []config.UpstreamConfig{{
				Name: "fixture-primary", ChannelUID: "fixture-primary", BaseURL: upstream.URL, ServiceType: "claude",
				APIKeys: []string{"fixture-primary-key"}, Status: "active", AllowUnknownContext: true, Priority: 1,
			}}
			if multiple {
				backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					t.Error("successful primary response must not contact the backup")
					w.WriteHeader(http.StatusInternalServerError)
				}))
				t.Cleanup(backup.Close)
				channels = append(channels, config.UpstreamConfig{
					Name: "fixture-backup", ChannelUID: "fixture-backup", BaseURL: backup.URL, ServiceType: "claude",
					APIKeys: []string{"fixture-backup-key"}, Status: "active", AllowUnknownContext: true, Priority: 2,
				})
			}
			cfg := setupMessagesTestConfigManager(t, channels)
			sch := newModelsTestScheduler(cfg)
			assert.Equal(t, multiple, sch.IsMultiChannelMode(scheduler.ChannelKindMessages))
			tracker := conversation.NewConversationTracker(time.Minute, time.Hour)
			t.Cleanup(tracker.Stop)
			sch.SetConversationComponents(tracker, nil)
			app := httpbridge.NewApp()
			env := &config.EnvConfig{ProxyAccessKey: "fixture-proxy-key", LogLevel: "debug", MaxRequestBodySize: 1024 * 1024}
			app.Post("/v1/messages", Handler(env, cfg, sch))
			client := httpbridge.Handler(app)
			for _, turn := range turns {
				req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(turn.body))
				req.Header.Set("x-api-key", "fixture-proxy-key")
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-Claude-Code-Session-Id", sessionID)
				got := httptest.NewRecorder()
				client.ServeHTTP(got, req)
				require.Equal(t, http.StatusOK, got.Code, got.Body.String())
			}
			entry, ok := tracker.GetConversationByUser("messages", sessionID)
			require.True(t, ok)
			assert.Equal(t, 1, entry.RequestCount)
			assert.Equal(t, title, entry.GeneratedTitle)
			assert.Equal(t, recap, entry.LastRecap)
			assert.Equal(t, task, entry.LastUserMessage)
			assert.Equal(t, []string{task}, entry.LastUserMessages)
			assert.EqualValues(t, len(turns), hits.Load())
		})
	}
}

func TestMessagesFollowupParsersAcceptStructuredAndPlainResponses(t *testing.T) {
	assert.Empty(t, extractTitleFromResponseText("  "))
	assert.Equal(t, "Plain title", extractTitleFromResponseText(` "Plain title" `))
	assert.Empty(t, extractRecapFromResponseText("  "))
	assert.Equal(t, "Alternate summary", extractRecapFromResponseText(`{"summary":" Alternate summary "}`))
	assert.Equal(t, "Quoted recap", extractRecapFromResponseText(`"Quoted recap"`))
	assert.Equal(t, "Plain recap", extractRecapFromResponseText(" Plain recap "))
}
