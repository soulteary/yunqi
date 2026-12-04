package gemini

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/entrybudget"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/racing"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGeminiNonStreamRejectsMalformedProviderBodiesBeforeWriting(t *testing.T) {
	longInvalid := `{"fixture":"` + strings.Repeat("x", 150) + `"}x`
	for _, tc := range []struct{ service, body string }{
		{"gemini", `{"candidates":[],"usageMetadata":{"promptTokenCount":"` + strings.Repeat("x", 150) + `"}}`},
		{"claude", longInvalid},
		{"openai", longInvalid},
		{"responses", longInvalid},
	} {
		t.Run(tc.service, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1beta/models/fixture:generateContent", nil))
			response := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.body))}
			usage, err := handleSuccess(c, response, tc.service, &config.EnvConfig{}, time.Now(), nil, "fixture-model", false, common.StreamPreflightTimeouts{})
			require.ErrorIs(t, err, common.ErrInvalidResponseBody)
			assert.Nil(t, usage)
			assert.Empty(t, recorder.Body.String())
			assert.Empty(t, recorder.Header().Get("Content-Type"))
		})
	}
}

func TestGeminiNonStreamCopilotResponsePreservesUsageBeforeClientRace(t *testing.T) {
	const native = `{"id":"resp_fixture","status":"completed","output":[{"type":"message","role":"assistant",` +
		`"content":[{"type":"output_text","text":"fixture translated answer"}]}],` +
		`"usage":{"input_tokens":15,"output_tokens":5,"cache_read_input_tokens":4}}`
	for _, tc := range []struct {
		name string
		lose bool
	}{
		{"delivered", false},
		{"other stream owns response", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1beta/models/fixture:generateContent", nil))
			if tc.lose {
				gate := racing.NewGate()
				require.True(t, gate.ClaimBy(1))
				httpbridge.SetValue(c, racing.ContextKeyGate, gate)
			}
			response := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(native))}
			env := &config.EnvConfig{Env: "production", EnableResponseLogs: true}
			usage, err := handleSuccess(c, response, "copilot", env, time.Now(), nil, "fixture-model", false, common.StreamPreflightTimeouts{})
			if tc.lose {
				require.ErrorIs(t, err, common.ErrRacingSuperseded)
				assert.Nil(t, usage)
				assert.Empty(t, recorder.Body.String())
				return
			}
			require.NoError(t, err)
			require.NotNil(t, usage)
			assert.Equal(t, 15, usage.InputTokens)
			assert.Equal(t, 5, usage.OutputTokens)
			var got types.GeminiResponse
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &got))
			require.Len(t, got.Candidates, 1)
			assert.Equal(t, "STOP", got.Candidates[0].FinishReason)
			require.NotNil(t, got.Candidates[0].Content)
			assert.Equal(t, "fixture translated answer", got.Candidates[0].Content.Parts[0].Text)
			require.NotNil(t, got.UsageMetadata)
			assert.Equal(t, 4, got.UsageMetadata.CachedContentTokenCount)
		})
	}
}

func TestGeminiNonStreamReportsReadFailureWithoutPartialBody(t *testing.T) {
	readFailure := errors.New("fixture upstream body failed")
	reader := io.MultiReader(strings.NewReader(`{"candidates":["fixture private partial answer"`), iotest.ErrReader(readFailure))
	response := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(reader)}
	recorder := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1beta/models/fixture:generateContent", nil))
	usage, err := handleSuccess(c, response, "gemini", &config.EnvConfig{}, time.Now(), nil, "fixture-model", false, common.StreamPreflightTimeouts{})
	require.ErrorIs(t, err, readFailure)
	assert.Nil(t, usage)
	assert.Equal(t, http.StatusInternalServerError, recorder.Code)
	assert.JSONEq(t, `{"error":{"code":500,"message":"Failed to read response","status":"INTERNAL"}}`, recorder.Body.String())
}

func TestGeminiFailoverKeepsBudgetAndExhaustionErrorsDistinct(t *testing.T) {
	for _, handler := range []struct {
		name, message string
		reply         func(fiber.Ctx, *common.FailoverError, error)
	}{
		{"channels", "All channels failed", handleAllChannelsFailed},
		{"keys", "All API keys failed", handleAllKeysFailed},
	} {
		for _, tc := range []struct {
			name, expected string
			err            error
			status         int
		}{
			{"quota", "entry_budget_exceeded", entrybudget.ErrQuota, http.StatusTooManyRequests},
			{"fallback", handler.message, nil, http.StatusServiceUnavailable},
			{"transport", "fixture transport failure", errors.New("fixture transport failure"), http.StatusServiceUnavailable},
		} {
			t.Run(handler.name+" "+tc.name, func(t *testing.T) {
				recorder := httptest.NewRecorder()
				c, _ := httpbridge.TestContext(recorder)
				httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1beta/models/fixture:generateContent", nil))
				handler.reply(c, nil, tc.err)
				assert.Equal(t, tc.status, recorder.Code)
				assert.Contains(t, recorder.Body.String(), tc.expected)
			})
		}
	}
}
