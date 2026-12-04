package common

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/providers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClaudeStreamPrefillOnlyReconstructsDiagnosticJSON(t *testing.T) {
	manager := bodyLoggingTestManager(t)
	_, err := manager.UpdateBodyLogging("fixture", "", config.BodyLoggingSettings{ResponseBodies: true, MaxBytes: 512})
	require.NoError(t, err)
	var logged bytes.Buffer
	previousOutput := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previousOutput) })

	for _, tc := range []struct {
		name, text, wantSummary string
	}{
		{name: "JSON continuation", text: `"fixture_result":"yes"}`, wantSummary: `{"fixture_result":"yes"}`},
		{name: "ordinary text remains omitted", text: "fixture plain text", wantSummary: "[OMITTED: non-JSON body, 18 bytes]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged.Reset()
			content, err := json.Marshal(tc.text)
			require.NoError(t, err)
			stream := `event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":` + string(content) + `}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_stop
data: {"type":"message_stop"}

`
			const request = `{"model":"fixture-model","messages":[{"role":"assistant","content":[{"type":"text","text":"fixture old prefill"}]},{"role":"user","content":[{"type":"text","text":"fixture user turn"}]},{"role":"assistant","content":[{"type":"text","text":"{"}]}]}`
			upstreamResp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(stream)),
			}
			writer := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(writer)
			env := &config.EnvConfig{Env: "development", EnableResponseLogs: true}
			_, err = HandleStreamResponse(c, upstreamResp, &providers.ClaudeProvider{}, env, time.Now(), &config.UpstreamConfig{}, []byte(request),
				"fixture-model", StreamPreflightTimeouts{FirstContentTimeoutMs: 2000})
			require.NoError(t, err)
			assert.Contains(t, logged.String(), "上游流式响应合成内容:\n"+tc.wantSummary)
			assert.NotContains(t, logged.String(), "fixture old prefill")
			assert.Contains(t, writer.Body.String(), `"text":`+string(content))
			assert.NotContains(t, writer.Body.String(), "fixture old prefill")
		})
	}
}
