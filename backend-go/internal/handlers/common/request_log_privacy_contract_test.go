package common

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequestLoggingKeepsMultipartAndVectorBodiesPrivate(t *testing.T) {
	manager := bodyLoggingTestManager(t)
	_, err := manager.UpdateBodyLogging("fixture", "", config.BodyLoggingSettings{
		RequestBodies: true, ResponseBodies: true, MaxBytes: 512,
	})
	require.NoError(t, err)
	var logOutput bytes.Buffer
	originalOutput := log.Writer()
	log.SetOutput(&logOutput)
	t.Cleanup(func() { log.SetOutput(originalOutput) })

	env := &config.EnvConfig{Env: "development", EnableRequestLogs: true, EnableResponseLogs: true}
	for _, tc := range []struct {
		api, contentType, reason string
	}{
		{"Vectors", "application/json", "[omitted for vectors]"},
		{"Messages", "multipart/form-data; boundary=fixture", "[multipart/form-data omitted]"},
	} {
		t.Run(tc.api, func(t *testing.T) {
			logOutput.Reset()
			const body = "fixture private attachment"
			req := httptest.NewRequest(http.MethodPost, "/fixture", strings.NewReader(body))
			req.Header.Set("Content-Type", tc.contentType)
			req.Header.Set("Authorization", "Bearer fixture-private-authorization")
			c, _ := httpbridge.TestContext(httptest.NewRecorder())
			httpbridge.SetRequest(c, req)
			LogOriginalRequest(c, []byte(body), env, tc.api)
			logRequestDetails(req, env, tc.api)
			got, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			assert.Equal(t, body, string(got))
			logged := logOutput.String()
			assert.Contains(t, logged, tc.reason)
			assert.NotContains(t, logged, body)
			assert.NotContains(t, logged, "fixture-private-authorization")
		})
	}

	logOutput.Reset()
	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	LogUpstreamResponseBody(c, []byte(`{"embedding":[0,1,2],"fixture":"private response marker"}`), env, "Vectors")
	assert.Contains(t, logOutput.String(), "[omitted for vectors]")
	assert.NotContains(t, logOutput.String(), "private response marker")
}

func TestOptedInHTTPLoggingRedactsHeadersAndRestoresRequestBody(t *testing.T) {
	manager := bodyLoggingTestManager(t)
	_, err := manager.UpdateBodyLogging("fixture", "", config.BodyLoggingSettings{
		RequestBodies: true, ResponseBodies: true, MaxBytes: 512,
	})
	require.NoError(t, err)
	var logOutput bytes.Buffer
	originalOutput := log.Writer()
	log.SetOutput(&logOutput)
	t.Cleanup(func() { log.SetOutput(originalOutput) })

	env := &config.EnvConfig{Env: "development", EnableRequestLogs: true, EnableResponseLogs: true}
	const body = `{"model":"fixture-model","input":"harmless fixture request"}`
	req := httptest.NewRequest(http.MethodPost, "/fixture", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", "fixture-private-key")
	logRequestDetails(req, env, "Responses")
	replayed, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	assert.Equal(t, body, string(replayed))

	c, _ := httpbridge.TestContext(httptest.NewRecorder())
	resp := &http.Response{Header: http.Header{
		"X-Api-Key":    {"fixture-private-response-key"},
		"X-Request-Id": {"fixture-response-id"},
	}}
	LogUpstreamResponse(c, resp, []byte(`{"result":"harmless fixture response"}`), env, "Responses")
	logged := logOutput.String()
	assert.Contains(t, logged, "harmless fixture request")
	assert.Contains(t, logged, "harmless fixture response")
	assert.Contains(t, logged, "fixture-response-id")
	assert.NotContains(t, logged, "fixture-private-key")
	assert.NotContains(t, logged, "fixture-private-response-key")
}
