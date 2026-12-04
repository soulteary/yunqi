package responses

import (
	"net/http"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLocalCompactionConvertsProviderStreamsIntoResponsesSummary(t *testing.T) {
	const summary = "The fixture summary is retained."
	for _, tc := range []struct {
		provider string
		frames   []string
	}{
		{provider: "claude", frames: []string{
			`{"type":"message_start","message":{"id":"msg_fixture","model":"fixture-model","usage":{"input_tokens":6,"output_tokens":0}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"The fixture summary is retained."}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`,
			`{"type":"message_stop"}`,
		}},
		{provider: "gemini", frames: []string{
			`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"The fixture summary is retained."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":6,"candidatesTokenCount":3,"totalTokenCount":9}}`,
		}},
		{provider: "openai", frames: []string{
			`{"id":"chatcmpl_fixture","model":"fixture-model","choices":[{"index":0,"delta":{"role":"assistant","content":"The fixture summary is retained."},"finish_reason":null}]}`,
			`{"id":"chatcmpl_fixture","model":"fixture-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":6,"completion_tokens":3,"total_tokens":9}}`,
			"[DONE]",
		}},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			var stream strings.Builder
			for _, frame := range tc.frames {
				stream.WriteString("data: " + frame + "\n\n")
			}
			req := types.ResponsesRequest{Model: "fixture-model", Input: "Summarize the fixture.", Stream: true}
			legacy, ok, failure := runLocalCompactFixture(t, strings.NewReader(stream.String()), func(c fiber.Ctx, response *http.Response) (bool, *compactError) {
				return handleLocalCompactStream(c, response, tc.provider, req, nil)
			})
			require.True(t, ok)
			require.Nil(t, failure)
			assert.True(t, legacy.Flushed)
			assert.Contains(t, legacy.Body.String(), summary)
			assert.Contains(t, legacy.Body.String(), "event: response.completed")

			v2, ok, failure := runLocalCompactV2Handler(t, strings.NewReader(stream.String()), true, tc.provider, req, nil)
			require.True(t, ok)
			require.Nil(t, failure)
			assertLocalCompactionItem(t, decodeLocalCompactionStream(t, v2.Body.String()), summary)
		})
	}
}
