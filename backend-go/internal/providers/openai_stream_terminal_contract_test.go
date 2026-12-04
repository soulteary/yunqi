package providers

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenAIProviderStreamSurfacesErrorsWithoutSuccessfulTerminal(t *testing.T) {
	const text = `data: {"model":"fixture-model","choices":[{"delta":{"content":"fixture first answer"}}]}` + "\n\n"
	const providerError = `data: {"error":{"message":"fixture provider unavailable"}}` + "\n\n"
	for _, tc := range []struct {
		name, expectedError string
		body                io.Reader
	}{
		{"provider event", "fixture provider unavailable", strings.NewReader(text + providerError)},
		{"stream read", "fixture body read failed", io.MultiReader(strings.NewReader(text), iotest.ErrReader(errors.New("fixture body read failed")))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events, streamErrors, err := (&OpenAIProvider{}).HandleStreamResponse(io.NopCloser(tc.body))
			require.NoError(t, err)
			wire := strings.Join(collectStreamEvents(events), "")
			assert.Contains(t, wire, "fixture first answer")
			assert.NotContains(t, wire, "event: message_stop")
			assert.NotContains(t, wire, "event: message_delta")
			select {
			case err := <-streamErrors:
				require.ErrorContains(t, err, tc.expectedError)
			default:
				t.Fatal("stream finished without its error")
			}
		})
	}
}

func TestOpenAIProviderStreamClosesThinkingAndTextBeforeToolCalls(t *testing.T) {
	const tool = `data: {"choices":[{"delta":{"tool_calls":[null,{"id":"call_fixture","function":{"name":"lookup","arguments":"{\"city\":\"Paris\"}"}}]}}]}` + "\n\n"
	const finish = `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n"
	for _, tc := range []struct{ name, first string }{
		{"thinking", `data: {"model":"fixture-model","choices":[{"delta":{"reasoning":"fixture first answer"}}]}`},
		{"text", `data: {"model":"fixture-model","choices":[{"delta":{"content":"fixture first answer"}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := tc.first + "\n\n" + tool + finish
			body := io.MultiReader(strings.NewReader(wire), iotest.ErrReader(io.ErrUnexpectedEOF))
			events, streamErrors, err := (&OpenAIProvider{}).HandleStreamResponse(io.NopCloser(body))
			require.NoError(t, err)
			out := strings.Join(collectStreamEvents(events), "")
			assert.Contains(t, out, "fixture first answer")
			assert.Contains(t, out, `"id":"call_fixture"`)
			assert.Contains(t, out, `"name":"lookup"`)
			assert.Contains(t, out, "Paris")
			firstStop, toolStart := strings.Index(out, "event: content_block_stop"), strings.Index(out, `"id":"call_fixture"`)
			require.GreaterOrEqual(t, firstStop, 0)
			assert.Less(t, firstStop, toolStart)
			assert.NotContains(t, out, "event: message_stop")
			select {
			case err := <-streamErrors:
				t.Fatalf("unexpected tool stream disconnect error: %v", err)
			default:
			}
		})
	}
}

func TestOpenAIProviderStreamSkipsInvalidChunksAndEmitsLengthStop(t *testing.T) {
	const wire = "event: fixture\ndata: {bad\n\n" +
		`data: {"choices":[null]}` + "\n\n" +
		`data: {"choices":[{"delta":null}]}` + "\n\n" +
		`data: {"model":"fixture-model","choices":[{"delta":{"content":"fixture text"}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"reasoning":"fixture thought after text"},"finish_reason":"length"}]}` + "\n\n"
	events, streamErrors, err := (&OpenAIProvider{}).HandleStreamResponse(io.NopCloser(strings.NewReader(wire)))
	require.NoError(t, err)
	all := collectStreamEvents(events)
	out := strings.Join(all, "")
	assert.Contains(t, out, "fixture text")
	assert.Contains(t, out, "fixture thought after text")
	assert.Equal(t, 2, strings.Count(out, "event: content_block_stop"))
	assert.Equal(t, 1, strings.Count(out, "event: message_stop"))
	messageDelta := extractMessageDelta(t, all)
	assert.Equal(t, map[string]any{"stop_reason": "max_tokens", "stop_details": nil}, messageDelta["delta"])
	select {
	case err := <-streamErrors:
		t.Fatalf("unexpected stream error: %v", err)
	default:
	}
}
