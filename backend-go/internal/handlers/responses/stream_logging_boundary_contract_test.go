package responses

import (
	"bytes"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/handlers/common"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponsesStreamLogsDevelopmentBodyWithRedaction(t *testing.T) {
	manager := setupResponsesTestConfigManager(t, nil)
	previous := config.RuntimeBodyLogging()
	_, err := manager.UpdateBodyLogging("responses-fixture", "", config.BodyLoggingSettings{ResponseBodies: true, MaxBytes: 2048})
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := manager.UpdateBodyLogging("responses-fixture", "", previous)
		assert.NoError(t, err)
	})
	const credential = "fixture-private-stream-code"
	const rawTerminal = `data: {"type":"response.completed","response":{"id":"resp_watchdog","authorization":"` + credential +
		`","usage":{"input_tokens":19,"output_tokens":3,"total_tokens":22}}}` + "\n\n"
	for _, tc := range []struct {
		name    string
		env     string
		body    string
		wantLog string
	}{
		{"production omits body", "production", watchdogFirstDelta + watchdogSecondDelta + rawTerminal, ""},
		{"development omits non-JSON synthesized text", "development", watchdogFirstDelta + watchdogSecondDelta + rawTerminal, "[OMITTED: non-JSON body, "},
		{"development redacts raw fallback", "development", watchdogFirstDelta + rawTerminal + "data: {\n\n", `"authorization":"[REDACTED]"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			original := log.Writer()
			log.SetOutput(&output)
			t.Cleanup(func() { log.SetOutput(original) })

			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
			response := responsesFoldTestResp(tc.body)
			response.Header.Set("X-Api-Key", credential)
			env := &config.EnvConfig{Env: tc.env, LogLevel: "debug", EnableResponseLogs: true}
			usage, err := handleStreamSuccess(c, response, "responses", env, nil, time.Now(),
				&types.ResponsesRequest{Model: "fixture-model"}, nil, common.StreamPreflightTimeouts{})
			require.NoError(t, err)
			require.NotNil(t, usage)
			assert.Equal(t, 19, usage.InputTokens)
			assert.Contains(t, recorder.Body.String(), "Here is the ")
			assert.Contains(t, recorder.Body.String(), "response.completed")
			log.SetOutput(original)
			captured := output.String()
			assert.Contains(t, captured, "[Responses-Stream-Token] InputTokens=19, OutputTokens=3")
			assert.NotContains(t, captured, credential)
			if tc.wantLog == "" {
				assert.NotContains(t, captured, "requested summary")
				assert.NotContains(t, captured, `"type":"response.completed"`)
				assert.NotContains(t, captured, "[OMITTED: non-JSON body, ")
			} else {
				assert.Contains(t, captured, tc.wantLog)
			}
		})
	}
}

func TestResponsesCommittedWriterErrorPreservesUpstreamUsage(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"disconnected", syscall.EPIPE},
		{"unexpected failure", errors.New("fixture response writer failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writer := &responsesCommittedErrorWriter{ResponseRecorder: httptest.NewRecorder(), err: tc.err}
			body := io.NopCloser(strings.NewReader(watchdogFirstDelta + watchdogSecondDelta + watchdogCompletion))
			usage, err := runWatchdogFixture(writer, body, common.StreamPreflightTimeouts{})
			require.NoError(t, err)
			require.NotNil(t, usage)
			assert.Equal(t, 19, usage.InputTokens)
			assert.Equal(t, 3, usage.OutputTokens)
			assert.True(t, writer.Flushed)
			assert.Equal(t, 1, writer.rejected)
			assert.Contains(t, writer.Body.String(), "Here is the ")
			assert.NotContains(t, writer.Body.String(), "response.completed")
		})
	}
}

type responsesCommittedErrorWriter struct {
	*httptest.ResponseRecorder
	err      error
	rejected int
}

func (w *responsesCommittedErrorWriter) Write(data []byte) (int, error) {
	if strings.Contains(string(data), "requested summary") {
		w.rejected++
		return 0, w.err
	}
	return w.ResponseRecorder.Write(data)
}
