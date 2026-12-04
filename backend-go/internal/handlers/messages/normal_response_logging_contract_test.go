package messages

import (
	"bytes"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/soulteary/yunqi/internal/providers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMessagesNormalResponseLogsProtocolOnlyUnderDevelopmentPolicy(t *testing.T) {
	const clientBody = `{"model":"fixture-model","messages":[{"role":"user","content":"fixture prompt"}]}`
	const credential = "fixture-private-catalog-token"
	manager := setupMessagesTestConfigManager(t, nil)
	previous := config.RuntimeBodyLogging()
	_, err := manager.UpdateBodyLogging("messages-fixture", "", config.BodyLoggingSettings{ResponseBodies: true, MaxBytes: 2048})
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := manager.UpdateBodyLogging("messages-fixture", "", previous)
		assert.NoError(t, err)
	})

	for _, tc := range []struct {
		name      string
		wantDebug bool
	}{
		{name: "production"},
		{name: "development", wantDebug: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := httpbridge.TestContext(recorder)
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(clientBody))
			req.Header.Set("Accept", "application/json")
			httpbridge.SetRequest(c, req)
			upstreamReq := httptest.NewRequest(http.MethodPost, "https://provider.example.test/v1/messages", nil)
			upstreamReq.Header.Set("Accept", "application/json")
			raw := `{"id":"msg_fixture","type":"message","role":"assistant","model":"fixture-model","stop_reason":"end_turn","authorization":"` +
				credential + `","content":[{"type":"text","text":"fixture answer ` + strings.Repeat("sample ", 90) + `"}],"usage":{"input_tokens":3,"output_tokens":2}}`
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(raw)), Request: upstreamReq}
			env := &config.EnvConfig{Env: tc.name, LogLevel: "debug", EnableResponseLogs: true}

			var output bytes.Buffer
			original := log.Writer()
			log.SetOutput(&output)
			t.Cleanup(func() { log.SetOutput(original) })
			usage, err := handleNormalResponse(c, resp, &providers.ClaudeProvider{}, env, time.Now(),
				[]byte(clientBody), &config.UpstreamConfig{ServiceType: "claude"}, "fixture-key")
			require.NoError(t, err)
			require.NotNil(t, usage)
			require.Equal(t, http.StatusOK, recorder.Code)
			assert.Contains(t, recorder.Body.String(), "fixture answer")

			log.SetOutput(original)
			captured := output.String()
			assert.NotContains(t, captured, credential)
			if tc.wantDebug {
				assert.Contains(t, captured, "[Messages-Protocol-Debug]")
				assert.Contains(t, captured, `client_accept="application/json", upstream_accept="application/json"`)
				assert.Contains(t, captured, "json_valid=true, looks_sse=false")
			} else {
				assert.NotContains(t, captured, "[Messages-Protocol-Debug]")
				assert.NotContains(t, captured, "fixture answer")
			}
		})
	}
}

func TestMessagesNormalResponseReturnsReadErrorWithoutPartialProviderBody(t *testing.T) {
	recorder := httptest.NewRecorder()
	c, _ := httpbridge.TestContext(recorder)
	httpbridge.SetRequest(c, httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
	readErr := errors.New("fixture body reader failed")
	reader := io.MultiReader(strings.NewReader(`{"partial":"fixture"`), iotest.ErrReader(readErr))
	resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(reader)}
	usage, err := handleNormalResponse(c, resp, &providers.ClaudeProvider{}, &config.EnvConfig{}, time.Now(), nil,
		&config.UpstreamConfig{ServiceType: "claude"}, "fixture-key")
	require.ErrorIs(t, err, readErr)
	assert.Nil(t, usage)
	assert.Equal(t, http.StatusInternalServerError, recorder.Code)
	assert.JSONEq(t, `{"error":"Failed to read response"}`, recorder.Body.String())
}
