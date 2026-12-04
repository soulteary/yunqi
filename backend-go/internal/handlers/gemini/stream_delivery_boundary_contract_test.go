package gemini

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/racing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const geminiStreamFixtureOpening = `data: {"candidates":[{"content":{"parts":[{"text":"fixture visible opening"}]}}]}` + "\n\n"

func TestGeminiCommittedStreamRejectsInvalidNativeTerminalEvents(t *testing.T) {
	for _, tc := range []struct{ name, terminal, reason string }{
		{"invalid finish reason type", `data: {"candidates":[{"finishReason":42}]}`, "finishReason"},
		{"failed generation", `data: {"candidates":[{"finishReason":"MALFORMED_RESPONSE"}]}`, "MALFORMED_RESPONSE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1beta/models/fixture:streamGenerateContent", nil))
			reader := &streamLineReader{remainder: geminiStreamFixtureOpening + tc.terminal + "\n\n", eof: true}
			usage, err := streamGeminiToGemini(c, reader, recorder, nil, false, common.StreamPreflightTimeouts{InactivityTimeoutMs: 1000},
				common.NewStreamProgressLogger("test", time.Now(), false))
			require.ErrorContains(t, err, tc.reason)
			assert.Nil(t, usage)
			assert.True(t, recorder.Flushed)
			wire := recorder.Body.String()
			assert.Contains(t, wire, "fixture visible opening")
			assert.Contains(t, wire, `"code":502`)
			assert.Contains(t, wire, tc.reason)
			assert.NotContains(t, wire, tc.terminal)
		})
	}
}

func TestGeminiStreamAbortsRepeatedProviderOutputWithTerminalError(t *testing.T) {
	const openaiOpening = `data: {"choices":[{"delta":{"content":"fixture visible opening"}}]}` + "\n\n"
	const claudeOpening = `data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"fixture visible opening"}}` + "\n\n"
	const responsesOpening = `data: {"type":"response.output_text.delta","delta":"fixture visible opening"}` + "\n\n"
	const phrase = "The fixture returned the same paragraph without making progress. " +
		"This full sentence was intentionally repeated in the test stream. "
	for _, tc := range []struct{ service, opening, frame string }{
		{"gemini", geminiStreamFixtureOpening, `data: {"candidates":[{"content":{"parts":[{"text":%q}]}}]}`},
		{"claude", claudeOpening, `data: {"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":%q}}`},
		{"openai", openaiOpening, `data: {"choices":[{"delta":{"content":%q}}]}`},
		{"responses", responsesOpening, `data: {"type":"response.output_text.delta","delta":%q}`},
	} {
		t.Run(tc.service, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1beta/models/fixture:streamGenerateContent", nil))
			fixture := tc.opening + strings.Repeat(fmt.Sprintf(tc.frame, phrase)+"\n\n", 40)
			response := &http.Response{Body: io.NopCloser(strings.NewReader(fixture))}
			defer response.Body.Close()
			usage, err := handleStreamSuccess(c, response, tc.service, &config.EnvConfig{}, time.Now(), "fixture-model",
				common.StreamPreflightTimeouts{FirstContentTimeoutMs: 1000, InactivityTimeoutMs: 1000})
			require.ErrorIs(t, err, common.ErrStreamRepetitionLoop)
			assert.Nil(t, usage)
			assert.True(t, recorder.Flushed)
			wire := recorder.Body.String()
			assert.Contains(t, wire, "fixture visible opening")
			assert.Contains(t, wire, `"code":500`)
			assert.Contains(t, wire, "model stuck in repetition loop")
			assert.Less(t, strings.Count(wire, phrase), 40)
		})
	}
}

func TestGeminiCommittedNativeStreamReturnsReadErrorWithAccumulatedUsage(t *testing.T) {
	upstreamError := errors.New("fixture read failed after data")
	const usageFrame = `data: {"usageMetadata":{"promptTokenCount":11,"cachedContentTokenCount":4,"candidatesTokenCount":3}}` + "\n"
	recorder := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1beta/models/fixture:streamGenerateContent", nil))
	reader := &streamLineReader{remainder: geminiStreamFixtureOpening + usageFrame, err: upstreamError}
	usage, err := streamGeminiToGemini(c, reader, recorder, nil, false, common.StreamPreflightTimeouts{InactivityTimeoutMs: 1000},
		common.NewStreamProgressLogger("test", time.Now(), false))
	require.ErrorIs(t, err, upstreamError)
	require.NotNil(t, usage)
	assert.Equal(t, 7, usage.InputTokens)
	assert.Equal(t, 3, usage.OutputTokens)
	assert.True(t, recorder.Flushed)
	assert.True(t, strings.HasSuffix(recorder.Body.String(), usageFrame+"\n"))
}

func TestGeminiStreamPrivacyAndCommitmentBoundary(t *testing.T) {
	manager := setupGeminiTestConfigManager(t, nil)
	previous := config.RuntimeBodyLogging()
	_, err := manager.UpdateBodyLogging("gemini-fixture", "", config.BodyLoggingSettings{ResponseBodies: true, MaxBytes: 2048})
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := manager.UpdateBodyLogging("gemini-fixture", "", previous)
		assert.NoError(t, err)
	})
	const secret = "fixture-gemini-private-key"
	const terminal = `data: {"candidates":[{"finishReason":"STOP"}],"authorization":"` + secret + "\"}\n\n"
	for _, lose := range []bool{false, true} {
		recorder := httptest.NewRecorder()
		c, _ := httpbridge.TestContext(recorder)
		httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1beta/models/fixture:streamGenerateContent", nil))
		if lose {
			gate := racing.NewGate()
			require.True(t, gate.ClaimBy(1))
			httpbridge.SetValue(c, racing.ContextKeyGate, gate)
		}
		response := &http.Response{Body: io.NopCloser(strings.NewReader(geminiStreamFixtureOpening + terminal))}
		response.Header = http.Header{"X-Api-Key": {secret}}
		var output bytes.Buffer
		original := log.Writer()
		log.SetOutput(&output)
		t.Cleanup(func() { log.SetOutput(original) })
		env := &config.EnvConfig{Env: "development", EnableResponseLogs: true}
		_, err := handleStreamSuccess(c, response, "gemini", env, time.Now(), "fixture-model", common.StreamPreflightTimeouts{InactivityTimeoutMs: 1000})
		_ = response.Body.Close()
		log.SetOutput(original)
		if lose {
			require.ErrorIs(t, err, common.ErrRacingSuperseded)
			assert.Empty(t, recorder.Body.String())
			continue
		}
		require.NoError(t, err)
		assert.Contains(t, recorder.Body.String(), "fixture visible opening")
		assert.Contains(t, output.String(), `"authorization":"[REDACTED]"`)
		assert.NotContains(t, output.String(), secret)
	}
}
