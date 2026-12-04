package common

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestClaudeMessageDeltaCompletesUsageWithoutDuplicatingTerminalEvents(t *testing.T) {
	const text = "fixture response contains enough words to exercise output estimation"
	request := []byte(`{"messages":[{"role":"user","content":"fixture prompt contains enough words to exercise input estimation"}]}`)
	for _, tc := range []struct {
		name, usage   string
		input, output int
	}{
		{name: "missing usage", input: utils.EstimateRequestTokens(request), output: utils.EstimateTokens(text)},
		{name: "placeholder usage", usage: `,"usage":{"input_tokens":0,"output_tokens":0}`, input: utils.EstimateRequestTokens(request), output: utils.EstimateTokens(text)},
		{name: "provider retains authority", usage: `,"usage":{"input_tokens":11,"output_tokens":3}`, input: 11, output: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writer := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(writer)
			env := &config.EnvConfig{LogLevel: "debug", EnableResponseLogs: true}
			events := make(chan string, 3)
			events <- "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + text + "\"}}\n\n"
			events <- "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}" + tc.usage + "}\n\n"
			events <- "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
			close(events)
			usage, err := ProcessStreamEvents(c, httpbridge.Writer(c), writer, events, nil, NewStreamContext(env), env, time.Now(), request, StreamPreflightTimeouts{})
			require.NoError(t, err)
			require.NotNil(t, usage)
			assert.Equal(t, tc.input, usage.InputTokens)
			assert.Equal(t, tc.output, usage.OutputTokens)
			body := writer.Body.String()
			assert.Equal(t, 1, strings.Count(body, "event: message_delta"))
			assert.Equal(t, 1, strings.Count(body, "event: message_stop"))
			_, delta, ok := strings.Cut(body, "event: message_delta\n")
			require.True(t, ok)
			payload := fixtureSingleEventPayload(t, delta)
			assert.EqualValues(t, tc.input, gjson.Get(payload, "usage.input_tokens").Int())
			assert.EqualValues(t, tc.output, gjson.Get(payload, "usage.output_tokens").Int())
			assert.Equal(t, "end_turn", gjson.Get(payload, "delta.stop_reason").String())
		})
	}
}
