package common

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpstreamRequestDiagnosticsRestoreNonReplayableBody(t *testing.T) {
	const payload = `{"model":" fixture-model ","generationConfig":{"thinkingConfig":{"thinkingBudget":25}}}`
	request, err := http.NewRequest(http.MethodPost, "https://example.test/fixture", io.NopCloser(strings.NewReader(payload)))
	require.NoError(t, err)
	require.Nil(t, request.GetBody)
	model, effort := extractActualRequestLogDetails(request)
	assert.Equal(t, "fixture-model", model)
	assert.Equal(t, "budget=25", effort)
	body, err := io.ReadAll(request.Body)
	require.NoError(t, err)
	assert.Equal(t, payload, string(body))
}

func TestUpstreamRequestDiagnosticsDoNotConsumeUnavailableOrMultipartBody(t *testing.T) {
	fixtureErr := errors.New("fixture body copy unavailable")
	var multipartOpened bool
	for _, tc := range []struct {
		name, contentType string
		getBody           func() (io.ReadCloser, error)
	}{
		{name: "copy unavailable", getBody: func() (io.ReadCloser, error) { return nil, fixtureErr }},
		{name: "copy cannot be read", getBody: func() (io.ReadCloser, error) { return io.NopCloser(iotest.ErrReader(fixtureErr)), nil }},
		{name: "multipart skipped", contentType: "multipart/form-data; boundary=fixture", getBody: func() (io.ReadCloser, error) {
			multipartOpened = true
			return nil, fixtureErr
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const payload = `{"model":"fixture-model","reasoning_effort":"high"}`
			request, err := http.NewRequest(http.MethodPost, "https://example.test/fixture", strings.NewReader(payload))
			require.NoError(t, err)
			request.Header.Set("Content-Type", tc.contentType)
			request.GetBody = tc.getBody
			model, effort := extractActualRequestLogDetails(request)
			assert.Empty(t, model)
			assert.Empty(t, effort)
			body, err := io.ReadAll(request.Body)
			require.NoError(t, err)
			assert.Equal(t, payload, string(body))
		})
	}
	assert.False(t, multipartOpened)
}
