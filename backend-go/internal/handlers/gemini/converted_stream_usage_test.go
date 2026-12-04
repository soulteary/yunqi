package gemini

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/require"
)

func TestGeminiConvertedStreamPreservesUsageAndFinish(t *testing.T) {
	for _, tc := range []struct {
		protocol           string
		frames             []string
		finish             string
		wirePrompt, cached int
	}{
		{
			protocol: "openai", finish: "MAX_TOKENS", wirePrompt: 12,
			frames: []string{
				`{"choices":[null]}`,
				`{"choices":[{"delta":{"content":"answer"}}]}`,
				`{"choices":[{"finish_reason":"length"}]}`,
				`{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":4}}`,
				`[DONE]`,
			},
		},
		{
			protocol: "responses", finish: "STOP", wirePrompt: 15, cached: 3,
			frames: []string{
				`{"type":"response.output_text.delta","delta":"answer"}`,
				`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":12,"output_tokens":4,"input_tokens_details":{"cached_tokens":3}}}}`,
			},
		},
		{
			protocol: "claude", finish: "STOP", wirePrompt: 12,
			frames: []string{
				`{"type":"content_block_delta","delta":null}`,
				`{"type":"content_block_delta","delta":{"type":"text_delta","text":"answer"}}`,
				`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":12,"output_tokens":4}}`,
			},
		},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			body := ": provider stream\n\ndata: invalid json\n\ndata: " + strings.Join(tc.frames, "\n\ndata: ") + "\n\n"
			response := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
			t.Cleanup(func() { require.NoError(t, response.Body.Close()) })
			w := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(w)
			usage, err := handleStreamSuccess(c, response, tc.protocol, &config.EnvConfig{EnableResponseLogs: true}, time.Now(), "gemini-fixture", common.StreamPreflightTimeouts{FirstContentTimeoutMs: 5000, InactivityTimeoutMs: 1000})
			require.NoError(t, err)
			require.Equal(t, &types.Usage{InputTokens: 12, OutputTokens: 4}, usage)
			require.Equal(t, "text/event-stream", w.Header().Get("Content-Type"))
			require.True(t, w.Flushed)

			var text, finish string
			var metadata *types.GeminiUsageMetadata
			for _, frame := range strings.Split(strings.TrimSpace(w.Body.String()), "\n\n") {
				require.True(t, strings.HasPrefix(frame, "data: "), frame)
				var chunk types.GeminiStreamChunk
				require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(frame, "data: ")), &chunk))
				if len(chunk.Candidates) > 0 {
					candidate := chunk.Candidates[0]
					if candidate.FinishReason != "" {
						finish = candidate.FinishReason
					}
					if candidate.Content != nil && len(candidate.Content.Parts) > 0 {
						text += candidate.Content.Parts[0].Text
					}
				}
				if chunk.UsageMetadata != nil {
					metadata = chunk.UsageMetadata
				}
			}
			require.Equal(t, "answer", text)
			require.Equal(t, tc.finish, finish)
			require.Equal(t, &types.GeminiUsageMetadata{
				PromptTokenCount: tc.wirePrompt, CandidatesTokenCount: 4, TotalTokenCount: tc.wirePrompt + 4, CachedContentTokenCount: tc.cached,
			}, metadata)
		})
	}
}

func TestGeminiConvertedStreamsReportPostCommitStall(t *testing.T) {
	for _, tc := range []struct{ protocol, first, second string }{
		{"openai", `{"choices":[{"delta":{"content":"first"}}]}`, `{"choices":[{"delta":{"content":"second"}}]}`},
		{"responses", `{"type":"response.output_text.delta","delta":"first"}`, `{"type":"response.output_text.delta","delta":"second"}`},
		{"claude", `{"type":"content_block_delta","delta":{"type":"text_delta","text":"first"}}`, `{"type":"content_block_delta","delta":{"type":"text_delta","text":"second"}}`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, writer := io.Pipe()
				defer r.Close()
				defer writer.Close()
				go func() {
					_, _ = io.WriteString(writer, "data: "+tc.first+"\n\n")
					_, _ = io.WriteString(writer, "data: "+tc.second+"\n\n")
				}()
				w := httptest.NewRecorder()
				c, _ := httpbridge.TestContext(w)
				response := &http.Response{StatusCode: http.StatusOK, Body: r}
				usage, err := handleStreamSuccess(c, response, tc.protocol, &config.EnvConfig{}, time.Now(), "gemini-fixture", common.StreamPreflightTimeouts{FirstContentTimeoutMs: 100, InactivityTimeoutMs: 100})
				require.ErrorIs(t, err, common.ErrStreamPostCommitStalled)
				require.Nil(t, usage)
				require.True(t, w.Flushed)
				require.Contains(t, w.Body.String(), `"text":"first"`)
				require.Contains(t, w.Body.String(), `"text":"second"`)
				require.NotContains(t, w.Body.String(), `"finishReason":"STOP"`)
			})
		})
	}
}
