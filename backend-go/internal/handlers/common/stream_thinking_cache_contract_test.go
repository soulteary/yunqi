package common

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/thinkingcache"
	"github.com/stretchr/testify/require"
)

func TestMessagesStreamStoresThinkingOnlyForUntruncatedHistory(t *testing.T) {
	for _, tc := range []struct {
		name      string
		truncated bool
	}{
		{"complete", false},
		{"truncated", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, env, recorder := streamThinkingCacheFixture(t, tc.truncated)
			request, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(request, httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
			_, err := ProcessStreamEvents(request, httpbridge.Writer(request), recorder, streamThinkingFixtureEvents(), nil, ctx, env, time.Now(), nil, StreamPreflightTimeouts{})
			require.NoError(t, err)
			require.Equal(t, "thinking", ctx.ContentBlockTypes[0])
			require.Equal(t, "text", ctx.ContentBlockTypes[1])
			cached, found := thinkingcache.LookupClaudeThinkingForContent(ctx.ThinkingCacheSessionID, "fixture reply")
			require.Equal(t, !tc.truncated, found)
			if tc.truncated {
				require.Empty(t, recorder.Body.String())
				return
			}
			require.Equal(t, "fixture reasoning", cached)
			require.Contains(t, recorder.Body.String(), "fixture reply")
		})
	}
}

func streamThinkingCacheFixture(t *testing.T, truncated bool) (*StreamContext, *config.EnvConfig, *httptest.ResponseRecorder) {
	t.Helper()
	env := &config.EnvConfig{EnableResponseLogs: true, LogLevel: "debug", SSEDebugLevel: "full"}
	ctx := NewStreamContext(env)
	ctx.ThinkingCollector = thinkingcache.NewClaudeStreamCollector()
	ctx.ThinkingCacheSessionID = t.Name()
	ctx.ToolUseTruncated = truncated
	return ctx, env, httptest.NewRecorder()
}

func streamThinkingFixtureEvents() <-chan string {
	frames := []string{
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"fixture reasoning"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"fixture reply"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"message_stop"}`,
	}
	events := make(chan string, len(frames))
	for _, frame := range frames {
		events <- "data: " + frame + "\n\n"
	}
	close(events)
	return events
}
