package gemini

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type geminiStreamAdapter func(
	fiber.Ctx, *streamLineReader, http.Flusher, string, *common.LimitedLogBuffer, bool,
	common.StreamPreflightTimeouts, *common.StreamProgressLogger,
) (*types.Usage, error)

func TestGeminiConvertedStreamsPreserveAlreadyDeliveredTextOnInterruption(t *testing.T) {
	for _, provider := range []struct {
		name, frame string
		convert     geminiStreamAdapter
	}{
		{"claude", `data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"fixture partial text"}}`, streamClaudeToGemini},
		{"openai", `data: {"choices":[{"delta":{"content":"fixture partial text"}}]}`, streamOpenAIToGemini},
		{"responses", `data: {"type":"response.output_text.delta","delta":"fixture partial text"}`, streamResponsesToGemini},
	} {
		readFailure := errors.New("fixture upstream read failed")
		for _, tc := range []struct {
			name     string
			readErr  error
			expected error
		}{
			{"timed out after delivery", nil, common.ErrStreamPostCommitStalled},
			{"read failed after delivery", readFailure, readFailure},
		} {
			t.Run(provider.name+" "+tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					recorder := httptest.NewRecorder()
					c, _ := httpbridge.TestContext(recorder)
					httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1beta/models/fixture:streamGenerateContent", nil))
					reader := &streamLineReader{remainder: provider.frame + "\n\n", err: tc.readErr}
					usage, err := provider.convert(c, reader, recorder, "fixture-model", nil, false,
						common.StreamPreflightTimeouts{InactivityTimeoutMs: 25}, common.NewStreamProgressLogger("test", time.Now(), false))
					require.ErrorIs(t, err, tc.expected)
					assert.Nil(t, usage)
					assert.True(t, recorder.Flushed)
					assert.Contains(t, recorder.Body.String(), "fixture partial text")
					assert.NotContains(t, recorder.Body.String(), `"finishReason":"STOP"`)
				})
			})
		}
	}
}

func TestGeminiOpenAIStreamKeepsFinishReasonsOnDone(t *testing.T) {
	const content = `data: {"choices":[{"delta":{"content":"fixture text"}}]}` + "\n\n"
	for _, tc := range []struct{ finish, expected string }{
		{"length", "MAX_TOKENS"},
		{"tool_calls", "STOP"},
		{"content_filter", "SAFETY"},
		{"provider_specific_stop", "STOP"},
	} {
		t.Run(tc.finish, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1beta/models/fixture:streamGenerateContent", nil))
			terminal := fmt.Sprintf(`data: {"choices":[{"delta":{},"finish_reason":%q}]}`, tc.finish)
			reader := &streamLineReader{remainder: content + terminal + "\n\ndata: [DONE]\n\n", eof: true}
			usage, err := streamOpenAIToGemini(c, reader, recorder, "fixture-model", nil, false,
				common.StreamPreflightTimeouts{InactivityTimeoutMs: 1000}, common.NewStreamProgressLogger("test", time.Now(), false))
			require.NoError(t, err)
			assert.Nil(t, usage)
			wire := recorder.Body.String()
			assert.Contains(t, wire, "fixture text")
			assert.Contains(t, wire, fmt.Sprintf(`"finishReason":%q`, tc.expected))
			assert.Equal(t, 1, strings.Count(wire, `"finishReason"`))
		})
	}
}
